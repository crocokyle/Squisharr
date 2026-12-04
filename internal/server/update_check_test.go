package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCompareSemver(t *testing.T) {
	if compareSemver("0.4.24", "0.4.9") <= 0 {
		t.Fatal("expected 0.4.24 > 0.4.9")
	}
	if compareSemver("0.5.0", "0.4.99") <= 0 {
		t.Fatal("expected 0.5.0 > 0.4.99")
	}
	if compareSemver("0.4.24", "0.4.24") != 0 {
		t.Fatal("expected 0.4.24 == 0.4.24")
	}
	if compareSemver("0.4.2", "0.4.24") >= 0 {
		t.Fatal("expected 0.4.2 < 0.4.24")
	}
}

func TestFetchLatestPublishedVersionFromGHCR(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = json.NewEncoder(w).Encode(map[string]string{"token": "test-tok"})
		case "/v2/crocokyle/squisharr/tags/list":
			if r.Header.Get("Authorization") != "Bearer test-tok" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "crocokyle/squisharr",
				"tags": []string{"latest", "sha-abc123", "0.4.9", "0.4.25", "0.4.23"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	got, err := fetchLatestPublishedVersion(context.Background(), srv.URL, "crocokyle/squisharr")
	if err != nil {
		t.Fatalf("fetchLatestPublishedVersion: %v", err)
	}
	if got != "0.4.25" {
		t.Fatalf("expected 0.4.25, got %q", got)
	}
}
