package conduitgo

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The corpus can only pin what an error contains, not what it leaves out: HTML, and the
// step, which is beside the message instead.
func TestRequestError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusBadGateway)
		w.Write([]byte("<h1>Oops</h1>"))
	}))
	defer srv.Close()

	def, err := Parse([]byte(`
name: t
steps:
  - id: s
    url: '"` + srv.URL + `/x"'
output:
  transform: '$conduit_text("s")'
`))
	if err != nil {
		t.Fatal(err)
	}
	_, err = Run(context.Background(), def, map[string]any{}, Options{})
	if err == nil || err.Error() != "Bad Gateway" {
		t.Fatalf("got %v, want only the status", err)
	}
	var failed *RequestError
	if !errors.As(err, &failed) || failed.Step != "s" || failed.Method != "GET" || failed.URL != srv.URL+"/x" {
		t.Errorf("got %#v, want the step, method and URL", err)
	}
}
