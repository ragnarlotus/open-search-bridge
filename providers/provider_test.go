package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func TestResultJSON(t *testing.T) {
	title := "Example title"
	snippet := "Example snippet"

	tests := []struct {
		name   string
		result Result
		want   string
	}{
		{
			name: "complete result",
			result: Result{
				Link:    "https://example.com/article",
				Title:   &title,
				Snippet: &snippet,
			},
			want: `{"link":"https://example.com/article","title":"Example title","snippet":"Example snippet"}`,
		},
		{
			name: "missing optional text",
			result: Result{
				Link: "https://example.com/article",
			},
			want: `{"link":"https://example.com/article","title":null,"snippet":null}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := json.Marshal(tt.result)
			if err != nil {
				t.Fatalf("marshal search result: %v", err)
			}
			if string(got) != tt.want {
				t.Errorf("JSON = %s; want %s", got, tt.want)
			}
		})
	}
}

func TestErrorCategory(t *testing.T) {
	tests := []struct {
		err  error
		want string
	}{
		{context.DeadlineExceeded, "timeout"},
		{context.Canceled, "cancelled"},
		{&HTTPStatusError{StatusCode: 429}, "http-status"},
		{ErrInvalidRequest, "invalid-request"},
		{ErrQueryTooLong, "query-too-long"},
		{ErrEncodeRequest, "request-build"},
		{ErrConstructRequest, "request-build"},
		{ErrTransport, "transport"},
		{ErrResponseRead, "response-read"},
		{ErrResponseTooLarge, "response-too-large"},
		{ErrInvalidResponse, "invalid-response"},
		{ErrInvalidResultURLs, "invalid-result-urls"},
		{errors.New("private upstream error"), "unknown"},
	}
	for _, tt := range tests {
		if got := ErrorCategory(fmt.Errorf("private-marker: %w", tt.err)); got != tt.want {
			t.Errorf("error category = %q; want %q", got, tt.want)
		}
	}
}
