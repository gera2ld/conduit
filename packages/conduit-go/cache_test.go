package conduitgo

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestInvalidResponseIsNotCached checks that a response failing its step's schema is
// requested again by the next run, rather than failing every run until it expires.
func TestInvalidResponseIsNotCached(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		if hits == 1 {
			fmt.Fprint(w, `{"error": "busy"}`)
			return
		}
		fmt.Fprint(w, `{"ok": true}`)
	}))
	defer srv.Close()

	def, err := Parse([]byte(`
name: flaky
steps:
  - id: a
    url: '"` + srv.URL + `/"'
    cache_ttl: 60
    output_schema: { type: object, required: [ok] }
output:
  transform: '$conduit_json("a").ok'
`))
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{Cache: NewCache()}
	if _, err := Run(t.Context(), def, nil, opts); err == nil || !strings.Contains(err.Error(), "output validation failed") {
		t.Fatalf("expected a validation error, got %v", err)
	}
	for range 2 {
		if out, err := Run(t.Context(), def, nil, opts); err != nil || out != true {
			t.Fatalf("expected true, got %v, %v", out, err)
		}
	}
	if hits != 2 {
		t.Fatalf("expected 2 requests, got %d", hits)
	}
}
