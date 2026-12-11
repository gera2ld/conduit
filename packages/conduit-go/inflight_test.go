package conduitgo

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Every caller waiting on a shared in-flight GET must get its response, not only
// the first one to receive it.
func TestInflightReachesEveryWaiter(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(50 * time.Millisecond)
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	def, err := Parse([]byte(`
name: t
steps:
  - id: s
    url: '"` + srv.URL + `/x"'
    cache_ttl: 300
output_transform: steps.s
`))
	if err != nil {
		t.Fatal(err)
	}

	const runs = 5
	cache := NewCache()
	outputs := make([]any, runs)
	errs := make([]error, runs)
	var wg sync.WaitGroup
	for i := range runs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			outputs[i], errs[i] = Run(context.Background(), def, map[string]any{}, Options{Cache: cache})
		}()
	}
	wg.Wait()

	if n := hits.Load(); n != 1 {
		t.Errorf("expected 1 request, got %d", n)
	}
	for i := range runs {
		if errs[i] != nil {
			t.Fatalf("run %d: %v", i, errs[i])
		}
		out, _ := outputs[i].(map[string]any)
		if out["ok"] != true {
			t.Errorf("run %d got %#v, want the response", i, outputs[i])
		}
	}
}
