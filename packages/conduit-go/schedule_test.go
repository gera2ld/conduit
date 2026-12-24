package conduitgo

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestStopsAfterFailure checks that a step still waiting when another fails is never
// sent, and that the failure itself is what gets reported.
func TestStopsAfterFailure(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/slow":
			time.Sleep(80 * time.Millisecond)
		case "/fail":
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	def, err := Parse([]byte(strings.ReplaceAll(`
name: stop
steps:
  - id: next
    url: '"BASE/next"'
    headers: { a: '$conduit_text("slow")' }
  - id: slow
    url: '"BASE/slow"'
  - id: fail
    url: '"BASE/fail"'
output_transform: '1'
`, "BASE", srv.URL)))
	if err != nil {
		t.Fatal(err)
	}
	_, err = Run(t.Context(), def, nil, Options{})
	var failed *RequestError
	if !errors.As(err, &failed) || failed.Step != "fail" {
		t.Fatalf("expected the failing step's error, got %v", err)
	}
	slices.Sort(seen)
	if !slices.Equal(seen, []string{"/fail", "/slow"}) {
		t.Fatalf("unexpected requests: %v", seen)
	}
}
