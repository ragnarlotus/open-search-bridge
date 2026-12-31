package providers

import (
	"encoding/json"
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
