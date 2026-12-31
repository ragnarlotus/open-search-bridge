package logging

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestNewUsesConfiguredLevel(t *testing.T) {
	tests := []struct {
		level string
		want  []string
	}{
		{"DEBUG", []string{"DEBUG", "INFO", "WARN", "ERROR"}},
		{"INFO", []string{"INFO", "WARN", "ERROR"}},
		{"WARN", []string{"WARN", "ERROR"}},
		{"ERROR", []string{"ERROR"}},
	}
	for _, tt := range tests {
		t.Run(tt.level, func(t *testing.T) {
			var output bytes.Buffer
			logger, err := New(tt.level, &output)
			if err != nil {
				t.Fatal(err)
			}
			logger.Debug("debug")
			logger.Info("info")
			logger.Warn("warn")
			logger.Error("error")
			lines := strings.Split(strings.TrimSpace(output.String()), "\n")
			if len(lines) != len(tt.want) {
				t.Fatalf("unexpected log output: %s", output.String())
			}
			for i, level := range tt.want {
				if !strings.Contains(lines[i], "level="+level+" ") {
					t.Errorf("log entry %d: %s; want level=%s", i, lines[i], level)
				}
			}
		})
	}
}

func TestNewRejectsInvalidSettings(t *testing.T) {
	if _, err := New("INVALID", io.Discard); err == nil {
		t.Error("expected invalid log level error")
	}
	if _, err := New("INFO", nil); err == nil {
		t.Error("expected missing log output error")
	}
}
