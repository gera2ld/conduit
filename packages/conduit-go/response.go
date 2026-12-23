package conduitgo

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/recolabs/gnata"
)

// rawResponse is a response as received, before any decoding.
type rawResponse struct {
	// headers has lowercase names; repeated headers are joined with ", ".
	headers map[string]any
	body    []byte
}

// stepResult is what a step produces: the auto-decoded value exposed as steps.<id>,
// and the response behind it.
type stepResult struct {
	data     any
	response *rawResponse
}

// decodeBase64 decodes a base64 string, and reports whether value is one.
func decodeBase64(value any) ([]byte, bool) {
	// Padding is optional. Go's decoder skips newlines, which the reference
	// implementation rejects, so reject them here too.
	text, ok := value.(string)
	if !ok || strings.ContainsAny(text, "\r\n") {
		return nil, false
	}
	data, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(text, "="))
	return data, err == nil
}

// decoder turns a step's response into an expression value.
type decoder func(id string, r *rawResponse) (any, error)

// perStep remembers results, so a large body is decoded at most once per run.
func perStep(decode decoder) decoder {
	var mu sync.Mutex
	results := map[string]any{}
	return func(id string, r *rawResponse) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		if v, ok := results[id]; ok {
			return v, nil
		}
		v, err := decode(id, r)
		if err == nil {
			results[id] = v
		}
		return v, err
	}
}

// bodyText decodes a body as text. The reference implementation's decoder drops a
// byte order mark.
func (r *rawResponse) bodyText() string {
	return strings.TrimPrefix(string(r.body), "\ufeff")
}

func responseDecoders() map[string]decoder {
	return map[string]decoder{
		"conduit_text": perStep(func(_ string, r *rawResponse) (any, error) {
			return r.bodyText(), nil
		}),
		"conduit_json": perStep(func(id string, r *rawResponse) (any, error) {
			var v any
			if err := json.Unmarshal([]byte(r.bodyText()), &v); err != nil {
				return nil, fmt.Errorf("response from step %q is not valid JSON", id)
			}
			return v, nil
		}),
		"conduit_base64": perStep(func(_ string, r *rawResponse) (any, error) {
			return base64.StdEncoding.EncodeToString(r.body), nil
		}),
		"conduit_headers": func(_ string, r *rawResponse) (any, error) {
			return r.headers, nil
		},
	}
}

// expressionFunctions are injected into an expression. Each takes a step id, and
// waits for that step's response before decoding it.
func expressionFunctions(decoders map[string]decoder, wait func(id string) (*stepResult, error)) *gnata.CustomEnvironment {
	functions := map[string]gnata.CustomFunc{}
	for name, decode := range decoders {
		functions[name] = func(args []any, _ any) (any, error) {
			id := "undefined"
			if len(args) > 0 && args[0] != nil {
				id = jsonScalar(args[0])
			}
			res, err := wait(id)
			if err != nil {
				return nil, err
			}
			return decode(id, res.response)
		}
	}
	return gnata.NewCustomEnvironment(functions)
}
