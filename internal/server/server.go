// Package server exposes the Open WebUI-compatible HTTP search endpoint.
package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/ragnarlotus/open-search-bridge/internal/search"
	"github.com/ragnarlotus/open-search-bridge/providers"
)

const (
	maxRequestBytes = 64 << 10
	responseTimeout = 10 * time.Second
)

// Searcher is the search operation required by the HTTP transport.
// The search service implements this interface.
type Searcher interface {
	Search(ctx context.Context, query string, count int) ([]providers.Result, error)
}

// Handler serves the authenticated search API. It does not own the
// listening socket or the application lifecycle.
type Handler struct {
	searcher Searcher
	keyHash  [sha256.Size]byte
	logger   *slog.Logger
}

var _ http.Handler = (*Handler)(nil)
var _ Searcher = (*search.Service)(nil)

func New(searcher Searcher, apiKey string, logger *slog.Logger) (*Handler, error) {
	if searcher == nil || logger == nil {
		return nil, errors.New("HTTP handler requires a search service and logger")
	}
	if apiKey == "" || strings.IndexFunc(apiKey, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) >= 0 {
		return nil, errors.New("HTTP handler requires an API key without whitespace or control characters")
	}
	return &Handler{
		searcher: searcher,
		keyHash:  sha256.Sum256([]byte(apiKey)),
		logger:   logger,
	}, nil
}

type searchRequest struct {
	Query string `json:"query"`
	Count int    `json:"count"`
}

type errorResponse struct {
	Error string `json:"error"`
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/search" {
		h.writeError(w, http.StatusNotFound, "not-found")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		h.writeError(w, http.StatusMethodNotAllowed, "method-not-allowed")
		return
	}
	if !h.authorized(r.Header) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		h.writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		h.writeError(w, http.StatusUnsupportedMediaType, "unsupported-media-type")
		return
	}

	if r.ContentLength > maxRequestBytes {
		h.writeError(w, http.StatusRequestEntityTooLarge, "request-too-large")
		return
	}
	body := http.MaxBytesReader(w, r.Body, maxRequestBytes)
	defer body.Close()

	data, err := io.ReadAll(body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			h.writeError(w, http.StatusRequestEntityTooLarge, "request-too-large")
		} else {
			h.writeError(w, http.StatusBadRequest, "invalid-request")
		}
		return
	}

	var request searchRequest
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		h.writeError(w, http.StatusBadRequest, "invalid-request")
		return
	}
	// Reject multiple JSON values and trailing non-whitespace content.
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		h.writeError(w, http.StatusBadRequest, "invalid-request")
		return
	}

	if strings.TrimSpace(request.Query) == "" || request.Count <= 0 {
		h.writeError(w, http.StatusBadRequest, "invalid-request")
		return
	}

	results, err := h.searcher.Search(r.Context(), request.Query, request.Count)
	if contextErr := r.Context().Err(); contextErr != nil {
		if errors.Is(contextErr, context.Canceled) {
			h.logger.Debug("HTTP search cancelled")
			return
		}
		h.writeSearchError(w, contextErr)
		return
	}
	if err != nil {
		h.writeSearchError(w, err)
		return
	}
	if results == nil {
		results = []providers.Result{}
	}
	h.writeJSON(w, http.StatusOK, results)
}

// Hash both keys to fixed-length values before comparing them. Never
// log the supplied authorization header or the configured key.
func (h *Handler) authorized(headers http.Header) bool {
	values := headers.Values("Authorization")
	if len(values) != 1 {
		return false
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return false
	}
	digest := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(digest[:], h.keyHash[:]) == 1
}

func (h *Handler) writeSearchError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, search.ErrInvalidSearch):
		h.writeError(w, http.StatusBadRequest, "invalid-request")
	case errors.Is(err, search.ErrNoProviderAvailable):
		h.writeError(w, http.StatusServiceUnavailable, "no-provider-available")
	case errors.Is(err, search.ErrSearchFailed):
		h.writeError(w, http.StatusBadGateway, "search-failed")
	case errors.Is(err, context.DeadlineExceeded):
		h.writeError(w, http.StatusGatewayTimeout, "request-timeout")
	default:
		h.writeError(w, http.StatusInternalServerError, "internal-error")
	}
}

func (h *Handler) writeError(w http.ResponseWriter, status int, code string) {
	level := slog.LevelWarn
	if status >= 500 {
		level = slog.LevelError
	}
	// Error codes are application-owned. Do not copy raw internal or
	// provider errors, request bodies, queries or headers into logs.
	h.logger.Log(context.Background(), level, "HTTP request failed", "status", status, "code", code)
	h.writeJSON(w, status, errorResponse{Error: code})
}

func (h *Handler) writeJSON(w http.ResponseWriter, status int, value any) {
	// Start the write timeout only after the search has completed, so
	// sequential provider failover is not cut short by an HTTP deadline.
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(responseTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		h.logger.Warn("failed to set HTTP response deadline")
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		h.logger.Warn("failed to write HTTP response", "status", status)
	}
}
