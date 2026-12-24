package conduitgo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/recolabs/gnata"
)

// defaultTimeout is in seconds, for steps that set no timeout.
const defaultTimeout = 10.0

const maxErrorText = 500

// RequestError is a step's request that failed. Its message is for whoever called the
// conduit, who knows nothing of its steps; the fields are for whoever wrote it, and are
// logged too.
type RequestError struct {
	Step    string
	Method  string
	URL     string
	Message string
	// Cause is the underlying error, if there is one. It can name the host.
	Cause error
}

func (e *RequestError) Error() string { return e.Message }

func (e *RequestError) Unwrap() error { return e.Cause }

// errorText is what a failed response says about itself. Only JSON and plain text are
// written for whoever reads an error, and a page of HTML isn't.
func errorText(contentType, text string) string {
	kind, _, _ := strings.Cut(contentType, ";")
	kind = strings.ToLower(strings.TrimSpace(kind))
	readable := kind == "application/json" ||
		strings.HasSuffix(kind, "+json") ||
		(strings.HasPrefix(kind, "text/") && kind != "text/html")
	if !readable {
		return ""
	}
	chars := []rune(strings.TrimSpace(text))
	if len(chars) > maxErrorText {
		return string(chars[:maxErrorText]) + "…"
	}
	return string(chars)
}

// resolveHeaders merges the header layers into what goes on the wire, lowest
// precedence first: the caller's headers, then the step's own.
//
// Names are lowercased on the way in. A header name is case-insensitive, so merging
// Authorization with a caller's authorization as distinct keys would send both, and
// which one the server kept would not be predictable from a Go map.
func resolveHeaders(run, step map[string]string) map[string]string {
	out := make(map[string]string, len(run)+len(step))
	for name, value := range run {
		out[strings.ToLower(name)] = value
	}
	for name, value := range step {
		out[strings.ToLower(name)] = value
	}
	return out
}

// CacheEntry is a cached GET response.
type CacheEntry struct {
	Expires time.Time
	Data    any
	// response is the undecoded response behind Data.
	response *rawResponse
}

// inflightCall is a request other steps may be awaiting. The owner sets res and
// err, then closes done; every waiter reads them after done is closed. A value
// sent on a channel would reach only one waiter, and the rest would read the
// zero value from the closed channel.
type inflightCall struct {
	done chan struct{}
	res  *stepResult
	err  error
}

// Cache maps a cache key to its entry, and tracks in-flight requests so
// concurrent steps requesting the same URL share one round trip. The caller owns
// it, so entries can be shared across runs.
type Cache struct {
	mu       sync.Mutex
	entries  map[string]CacheEntry
	inflight map[string]*inflightCall
}

func NewCache() *Cache {
	return &Cache{entries: map[string]CacheEntry{}, inflight: map[string]*inflightCall{}}
}

func (c *Cache) get(key string) (CacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	return e, ok
}

func (c *Cache) set(key string, e CacheEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[key] = e
}

// fresh returns the cached result for key unless it is missing or stale.
func (c *Cache) fresh(key string) *stepResult {
	hit, ok := c.get(key)
	if !ok {
		return nil
	}
	if time.Now().Before(hit.Expires) {
		return &stepResult{data: hit.Data, response: hit.response}
	}
	c.delete(key)
	return nil
}

func (c *Cache) delete(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, key)
}

// joinInflight atomically claims a key or joins the request already in flight.
// Checking and setting separately would let two concurrent steps both miss.
func (c *Cache) joinInflight(key string) (call *inflightCall, owner bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if existing, ok := c.inflight[key]; ok {
		return existing, false
	}
	call = &inflightCall{done: make(chan struct{})}
	c.inflight[key] = call
	return call, true
}

func (c *Cache) inflightDelete(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.inflight, key)
}

// Options configures a run.
type Options struct {
	Env   map[string]string
	Cache *Cache
	// Headers are sent on every request. A step's own headers win over them.
	Headers map[string]string
}

// Run executes a definition and returns its output: JSON data by default, a
// string when output.type is text, or []byte when it is binary_from_base64.
func Run(ctx context.Context, c *Conduit, input any, opts Options) (any, error) {
	env := opts.Env
	if env == nil {
		env = map[string]string{}
	}
	cache := opts.Cache
	if cache == nil {
		cache = NewCache()
	}

	// Callers build the input as a Go value, so it can carry `int`, `int64` and
	// friends. The expression engine only understands JSON's types, where every
	// number is a float64, so normalize once here rather than making every
	// definition defensive with $number() around each field.
	input = normalizeNumbers(input)

	if err := validateAgainst(c.InputSchema, input); err != nil {
		return nil, fmt.Errorf("Conduit %q input: %v", c.Name, err)
	}

	visible, err := c.resolveNeeds()
	if err != nil {
		return nil, err
	}

	sched := newSchedule(c.Steps)
	decoders := responseDecoders()
	envAny := toAnyMap(env)
	// newScope builds what one step's expressions can see. ids are the finished steps
	// to expose as steps.<id>; the output has no step of its own.
	newScope := func(stepID string, ids map[string]bool) evalScope {
		steps := make(map[string]any, len(ids))
		for id := range ids {
			steps[id] = sched.steps[id].res.data
		}
		return evalScope{
			ctx: map[string]any{"input": input, "steps": steps, "env": envAny},
			functions: expressionFunctions(decoders, func(id string) (*stepResult, error) {
				return sched.wait(stepID, id)
			}),
		}
	}
	run := func(s Step) (*stepResult, error) {
		for _, dep := range s.Needs {
			if _, err := sched.wait(s.ID, dep); err != nil {
				return nil, err
			}
		}
		return runStep(ctx, s, newScope(s.ID, visible[s.ID]), cache, opts, sched)
	}

	var wg sync.WaitGroup
	all := make(map[string]bool, len(c.Steps))
	for _, step := range c.Steps {
		all[step.ID] = true
		wg.Go(func() {
			res, err := run(step)
			sched.finish(step.ID, res, err)
		})
	}
	wg.Wait()
	if err := sched.failure(); err != nil {
		return nil, err
	}

	output := c.output()
	out, err := evalExpr(output.Transform, newScope("", all))
	if err != nil {
		return nil, fmt.Errorf("Conduit %q output transform failed: %v", c.Name, err)
	}
	if err := validateAgainst(c.OutputSchema, out); err != nil {
		return nil, fmt.Errorf("Conduit %q output: %v", c.Name, err)
	}
	return encodeOutput(c.Name, output.Type, out)
}

// encodeOutput turns what the output transform produced into what the caller gets.
func encodeOutput(name string, t PayloadType, out any) (any, error) {
	switch t {
	case PayloadText:
		if _, ok := out.(string); !ok {
			return nil, fmt.Errorf("Conduit %q: output.transform must evaluate to a string when output.type is \"text\"", name)
		}
	case PayloadBinaryFromBase64:
		data, ok := decodeBase64(out)
		if !ok {
			return nil, fmt.Errorf("Conduit %q: output.transform must evaluate to a base64 string when output.type is %q", name, t)
		}
		return data, nil
	}
	return out, nil
}

func toAnyMap(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// validated checks a response against the step's own schema, since steps sharing a
// response may expect different things of it.
func validated(s Step, res *stepResult) (*stepResult, error) {
	if err := validateAgainst(s.OutputSchema, res.data); err != nil {
		return nil, fmt.Errorf("Step %q output validation failed: %v", s.ID, err)
	}
	return res, nil
}

// runStep performs one request, or reuses the response of an identical one.
func runStep(ctx context.Context, s Step, scope evalScope, cache *Cache, opts Options, sched *schedule) (*stepResult, error) {
	rawURL, err := evalExpr(s.URL, scope)
	if err != nil {
		return nil, fmt.Errorf("Step %q: url: %v", s.ID, err)
	}
	urlStr, ok := rawURL.(string)
	if !ok || urlStr == "" {
		return nil, fmt.Errorf("Step %q: url must evaluate to a non-empty string", s.ID)
	}

	var query map[string]any
	if s.QueryTransform != nil {
		q, err := evalExpr(*s.QueryTransform, scope)
		if err != nil {
			return nil, fmt.Errorf("Step %q: query_transform: %v", s.ID, err)
		}
		if q != nil {
			m, ok := q.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("Step %q: query_transform must evaluate to an object", s.ID)
			}
			query = m
		}
	}

	// GET-only opt-in cache. A key of 0 (or absent) disables caching.
	ttl := 0.0
	if s.Method == MethodGet && s.CacheTTL != nil {
		ttl = *s.CacheTTL
	}
	var key string
	if ttl > 0 {
		key = cacheKey(s.Method, urlStr, query)
		if hit := cache.fresh(key); hit != nil {
			return validated(s, hit)
		}
	}

	// Every expression is evaluated before the request is shared as in-flight. One that
	// waits for a step wanting this same request would otherwise never finish.
	header, body, err := prepare(s, scope, opts)
	if err != nil {
		return nil, err
	}
	if sched.failure() != nil {
		return nil, fmt.Errorf("Step %q not sent: another step failed", s.ID)
	}

	// Steps run concurrently, so a shared cache entry only helps if an in-flight
	// request is also shared. Without this, two identical GETs would each issue their
	// own request and the second would miss.
	var call *inflightCall
	if key != "" {
		var owner bool
		call, owner = cache.joinInflight(key)
		if !owner {
			<-call.done
			if call.err != nil {
				return nil, call.err
			}
			return validated(s, call.res)
		}
		defer cache.inflightDelete(key)
	}

	// Another step may have finished this request since the first look at the cache.
	var res *stepResult
	if key != "" {
		res = cache.fresh(key)
	}
	reused := res != nil
	if !reused {
		res, err = fetch(ctx, s, urlStr, query, header, body)
	}
	if call != nil {
		call.res, call.err = res, err
		close(call.done)
	}

	if err != nil {
		return nil, err
	}
	// Validated first, so that a response this step rejects is not cached.
	if res, err = validated(s, res); err != nil {
		return nil, err
	}
	if key != "" && !reused {
		cache.set(key, CacheEntry{Expires: time.Now().Add(time.Duration(ttl * float64(time.Second))), Data: res.data, response: res.response})
	}
	return res, nil
}

// prepare evaluates a step's headers and body. A nil body means none is sent.
func prepare(s Step, scope evalScope, opts Options) (http.Header, []byte, error) {
	var body []byte
	var contentType string
	payload := s.body()
	if s.Method != MethodGet && payload != nil {
		value, err := evalExpr(payload.Transform, scope)
		if err != nil {
			return nil, nil, fmt.Errorf("Step %q: body: %v", s.ID, err)
		}
		if value != nil {
			buf, ct, err := encodeBody(payload.Type, value)
			if err != nil {
				return nil, nil, fmt.Errorf("Step %q: %v", s.ID, err)
			}
			body, contentType = buf, ct
		}
	}

	stepHeaders := map[string]string{}
	for name, src := range s.Headers {
		v, eErr := evalRaw(src, scope)
		if eErr != nil {
			return nil, nil, fmt.Errorf("Step %q: header %q: %v", s.ID, name, eErr)
		}
		// An expression evaluating to undefined must reach the server as the
		// literal text "undefined", because the reference implementation coerces
		// header values with String(...) and String(undefined) is "undefined".
		// The corpus pins this, so it is replicated deliberately rather than
		// "fixed" here — see unset-env-var-becomes-literal-undefined.
		if v == nil {
			stepHeaders[name] = "undefined"
			continue
		}
		stepHeaders[name] = queryScalar(gnata.NormalizeValue(v))
	}
	header := http.Header{}
	// Set rather than assign into the map: Set canonicalizes, so the resolved
	// names cannot end up beside a differently-cased duplicate, and the transport
	// finds the User-Agent it is required to suppress its own.
	for name, value := range resolveHeaders(opts.Headers, stepHeaders) {
		header.Set(name, value)
	}
	// The content type is a default, since text may be XML and JSON may be a more
	// specific type. Only the generated multipart header names the boundary, so that
	// one has to win.
	isMultipart := strings.HasPrefix(contentType, "multipart/")
	if contentType != "" && (isMultipart || header.Get("content-type") == "") {
		header.Set("content-type", contentType)
	}
	return header, body, nil
}

// bodyReader keeps "no body" apart from an empty one.
func bodyReader(body []byte) io.Reader {
	if body == nil {
		return nil
	}
	return bytes.NewReader(body)
}

func fetch(ctx context.Context, s Step, urlStr string, query map[string]any, header http.Header, body []byte) (*stepResult, error) {
	method := s.Method
	if method == "" {
		method = MethodGet
	}
	fail := func(message string, cause error) error {
		errLog.Printf("[conduit] Step %s %s %s failed: %s", s.ID, method, urlStr, message)
		return &RequestError{Step: s.ID, Method: string(method), URL: urlStr, Message: message, Cause: cause}
	}

	parsed, err := url.Parse(urlStr)
	if err != nil || !parsed.IsAbs() {
		return nil, fail("Invalid URL", err)
	}
	// query_transform REPLACES the whole query string, including any the URL
	// already carried. Start from empty rather than merging.
	if query != nil {
		parsed.RawQuery = encodeValues(query)
	} else {
		parsed.RawQuery = escapeQuery(parsed.RawQuery)
	}

	timeout := defaultTimeout
	if s.Timeout != nil {
		timeout = *s.Timeout
	}
	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout*float64(time.Second)))
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, string(method), parsed.String(), bodyReader(body))
	if err != nil {
		return nil, fail(err.Error(), err)
	}
	req.Header = header

	unreachable := func(err error) error {
		if ctx.Err() == nil && errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
			unit := "seconds"
			if timeout == 1 {
				unit = "second"
			}
			return fail(fmt.Sprintf("Timed out after %v %s", timeout, unit), err)
		}
		return fail("Could not reach the server", err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, unreachable(err)
	}
	defer res.Body.Close()

	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, unreachable(err)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		message := errorText(res.Header.Get("Content-Type"), (&rawResponse{body: raw}).bodyText())
		if message == "" {
			// Match the reference implementation, which reports the bare status text
			// (e.g. "Not Found") rather than Go's "404 Not Found".
			message = statusText(res)
		}
		return nil, fail(message, nil)
	}
	// Parse as JSON when possible, otherwise keep the raw text.
	var data any
	response := &rawResponse{body: raw}
	if err := json.Unmarshal([]byte(response.bodyText()), &data); err != nil {
		data = response.bodyText()
	}
	headers := make(map[string]any, len(res.Header))
	for name, values := range res.Header {
		headers[strings.ToLower(name)] = strings.Join(values, ", ")
	}
	response.headers = headers
	return &stepResult{data: data, response: response}, nil
}

// escapeQuery escapes what a URL may not carry in its query, such as a space, and leaves
// existing escapes alone. net/url does this for the path only.
func escapeQuery(raw string) string {
	var b strings.Builder
	for i := range len(raw) {
		if c := raw[i]; c <= ' ' || c >= 0x7f || strings.IndexByte(`"'<>`, c) >= 0 {
			fmt.Fprintf(&b, "%%%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// queryScalar is jsonScalar for query parameters and headers, where the reference
// implementation sends null as the text "null".
func queryScalar(v any) string {
	if v == nil {
		return "null"
	}
	return jsonScalar(v)
}

// encodeValues renders an object as a query string, sorted by key.
func encodeValues(values map[string]any) string {
	q := url.Values{}
	for k, v := range values {
		// An array value repeats the key with a `[]` suffix: tag[]=a&tag[]=b
		if arr, ok := v.([]any); ok {
			key := k
			if !strings.HasSuffix(key, "[]") {
				key += "[]"
			}
			for _, item := range arr {
				q.Add(key, queryScalar(item))
			}
			continue
		}
		q.Add(k, queryScalar(v))
	}
	return q.Encode()
}

// encodeBody renders a body transform's value for the wire and names its content type.
func encodeBody(t PayloadType, value any) ([]byte, string, error) {
	switch t {
	case PayloadForm:
		fields, ok := value.(map[string]any)
		if !ok {
			return nil, "", fmt.Errorf("body.transform must evaluate to an object when body.type is %q", t)
		}
		return encodeForm(fields)
	case PayloadBinaryFromBase64:
		data, ok := decodeBase64(value)
		if !ok {
			return nil, "", fmt.Errorf("body.transform must evaluate to a base64 string when body.type is %q", t)
		}
		return data, "application/octet-stream", nil
	case PayloadText:
		text, ok := value.(string)
		if !ok {
			return nil, "", fmt.Errorf("body.transform must evaluate to a string when body.type is %q", t)
		}
		return []byte(text), "text/plain; charset=utf-8", nil
	}
	buf, err := json.Marshal(value)
	if err != nil {
		return nil, "", fmt.Errorf("body.transform: %v", err)
	}
	return buf, "application/json", nil
}

// cacheKey is method + url + query sorted by key. Headers are deliberately NOT
// part of the key.
func cacheKey(m Method, urlStr string, query map[string]any) string {
	if len(query) == 0 {
		return fmt.Sprintf("%s %s", m, urlStr)
	}
	keys := make([]string, 0, len(query))
	for k := range query {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var parts []string
	for _, k := range keys {
		v := query[k]
		if arr, ok := v.([]any); ok {
			key := k
			if !strings.HasSuffix(key, "[]") {
				key += "[]"
			}
			for _, item := range arr {
				parts = append(parts, url.QueryEscape(key)+"="+url.QueryEscape(queryScalar(item)))
			}
			continue
		}
		parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(queryScalar(v)))
	}
	return fmt.Sprintf("%s %s?%s", m, urlStr, strings.Join(parts, "&"))
}
