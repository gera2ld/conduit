package conduitgo

import (
	"fmt"
	"maps"
	"math"
	"strings"

	"gopkg.in/yaml.v3"
)

// Method is an HTTP method. Only these five parse; anything else is rejected.
type Method string

const (
	MethodGet    Method = "GET"
	MethodPost   Method = "POST"
	MethodPut    Method = "PUT"
	MethodPatch  Method = "PATCH"
	MethodDelete Method = "DELETE"
)

// PayloadType selects how a transform's value becomes a body or a run's output. Empty
// means json.
type PayloadType string

const (
	PayloadJSON PayloadType = "json"
	// PayloadForm is for request bodies only.
	PayloadForm             PayloadType = "form"
	PayloadText             PayloadType = "text"
	PayloadBinaryFromBase64 PayloadType = "binary_from_base64"
)

// Payload is a step's body or a run's output: an expression, and what to make of its
// value.
type Payload struct {
	Type      PayloadType `yaml:"type"`
	Transform string      `yaml:"transform"`
}

// UnmarshalYAML rejects unknown keys, so that a misspelled `type` is not ignored.
func (p *Payload) UnmarshalYAML(node *yaml.Node) error {
	type plain Payload
	if err := node.Decode((*plain)(p)); err != nil {
		return err
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if key := node.Content[i].Value; key != "type" && key != "transform" {
			return fmt.Errorf("Unrecognized key: %q", key)
		}
	}
	return nil
}

// validate checks a payload found in the field called name.
func (p *Payload) validate(name string) error {
	if p.Transform == "" {
		return fmt.Errorf("%s.transform must not be empty", name)
	}
	switch p.Type {
	case "", PayloadJSON, PayloadText, PayloadBinaryFromBase64:
		return nil
	case PayloadForm:
		if name == "body" {
			return nil
		}
	}
	return fmt.Errorf("invalid %s.type %q", name, p.Type)
}

// maxTimeout is the most seconds a step may ask for.
const maxTimeout = 300.0

// Step is one HTTP request. Unknown fields are tolerated, matching the runtime
// parser: a typo in a step is silently ignored rather than rejected.
type Step struct {
	ID             string            `yaml:"id"`
	URL            string            `yaml:"url"`
	Method         Method            `yaml:"method"`
	Headers        map[string]string `yaml:"headers"`
	QueryTransform *string           `yaml:"query_transform"`
	Body           *Payload          `yaml:"body"`
	// Deprecated: use Body. The same as a json body with this transform.
	BodyTransform *string  `yaml:"body_transform"`
	Needs         []string `yaml:"needs"`
	CacheTTL      *float64 `yaml:"cache_ttl"`
	// Timeout is how many seconds the request may take, 10 by default.
	Timeout      *float64 `yaml:"timeout"`
	OutputSchema any      `yaml:"output_schema"`
}

// Conduit is a parsed definition.
type Conduit struct {
	Schema       string   `yaml:"$schema"`
	Name         string   `yaml:"name"`
	Description  string   `yaml:"description"`
	InputSchema  any      `yaml:"input_schema"`
	OutputSchema any      `yaml:"output_schema"`
	Steps        []Step   `yaml:"steps"`
	Output       *Payload `yaml:"output"`
	// Deprecated: use Output. The same as a json output with this transform.
	OutputTransform string `yaml:"output_transform"`
}

// body returns the step's body, however it was written, or nil.
func (s Step) body() *Payload {
	if s.Body == nil && s.BodyTransform != nil {
		return &Payload{Transform: *s.BodyTransform}
	}
	return s.Body
}

// output returns the run's output, however it was written.
func (c *Conduit) output() *Payload {
	if c.Output == nil {
		return &Payload{Transform: c.OutputTransform}
	}
	return c.Output
}

// topLevelKeys is the complete set of keys accepted at the top level. Anything
// else is a parse error, so a typo like `inputschema` fails loudly.
var topLevelKeys = map[string]bool{
	"$schema": true, "name": true, "description": true,
	"input_schema": true, "output_schema": true,
	"steps": true, "output": true, "output_transform": true,
}

func validMethod(m Method) bool {
	switch m {
	case MethodGet, MethodPost, MethodPut, MethodPatch, MethodDelete:
		return true
	}
	return false
}

// Parse decodes a YAML or JSON definition.
//
// The asymmetry with the reference implementation is deliberate and load-bearing:
// unknown TOP-LEVEL keys are an error, unknown STEP keys are ignored. A single
// consistent policy would break half the definitions in the corpus.
func Parse(src []byte) (*Conduit, error) {
	var probe map[string]any
	if err := yaml.Unmarshal(src, &probe); err != nil {
		return nil, fmt.Errorf("invalid conduit: %v", err)
	}
	for k := range probe {
		if !topLevelKeys[k] {
			return nil, fmt.Errorf("invalid conduit: Unrecognized key: %q", k)
		}
	}

	var c Conduit
	if err := yaml.Unmarshal(src, &c); err != nil {
		return nil, fmt.Errorf("invalid conduit: %v", err)
	}

	if c.Name == "" {
		return nil, fmt.Errorf("invalid conduit: name must not be empty")
	}
	if len(c.Steps) == 0 {
		return nil, fmt.Errorf("invalid conduit: steps must contain at least one step")
	}
	if c.Output != nil {
		if c.OutputTransform != "" {
			return nil, fmt.Errorf("invalid conduit: output and output_transform are both set; use output")
		}
		if err := c.Output.validate("output"); err != nil {
			return nil, fmt.Errorf("invalid conduit: %v", err)
		}
	} else if strings.TrimSpace(c.OutputTransform) == "" {
		return nil, fmt.Errorf("invalid conduit: output is required")
	}

	ids := make(map[string]int, len(c.Steps))
	for i, s := range c.Steps {
		if s.ID == "" {
			return nil, fmt.Errorf("invalid conduit: step %d: id must not be empty", i)
		}
		if s.URL == "" {
			return nil, fmt.Errorf("invalid conduit: step %q: url must not be empty", s.ID)
		}
		if n, dup := ids[s.ID]; dup {
			return nil, fmt.Errorf("invalid conduit: Duplicate step id %q (steps %d and %d)", s.ID, n, i)
		}
		ids[s.ID] = i

		if s.Method == "" {
			// Assign through the index: `s` is a copy, so setting the field on it
			// would not update the stored step.
			c.Steps[i].Method = MethodGet
		} else if !validMethod(s.Method) {
			return nil, fmt.Errorf("invalid conduit: step %q: invalid method %q", s.ID, s.Method)
		}
		if s.Body != nil {
			if s.BodyTransform != nil {
				return nil, fmt.Errorf("invalid conduit: Step %q has both body and body_transform; use body", s.ID)
			}
			if err := s.Body.validate("body"); err != nil {
				return nil, fmt.Errorf("invalid conduit: step %q: %v", s.ID, err)
			}
		}
		if s.CacheTTL != nil && (*s.CacheTTL < 0 || math.IsNaN(*s.CacheTTL)) {
			return nil, fmt.Errorf("invalid conduit: step %q: cache_ttl must be >= 0", s.ID)
		}
		if s.Timeout != nil && !(*s.Timeout > 0 && *s.Timeout <= maxTimeout) {
			return nil, fmt.Errorf("invalid conduit: step %q: timeout must be more than 0 and at most %v seconds", s.ID, maxTimeout)
		}
	}

	// needs must name a step that exists. Cycles are NOT rejected here: they
	// surface at run time, matching the reference implementation.
	for i, s := range c.Steps {
		for _, dep := range s.Needs {
			if _, ok := ids[dep]; !ok {
				return nil, fmt.Errorf("invalid conduit: needs unknown step %q", dep)
			}
		}
		_ = i
	}
	return &c, nil
}

// resolveNeeds returns, for each step, the steps its needs name, directly or through
// another step. A cycle is reported here rather than at parse time, matching the
// reference.
func (c *Conduit) resolveNeeds() (map[string]map[string]bool, error) {
	byID := make(map[string]Step, len(c.Steps))
	for _, s := range c.Steps {
		byID[s.ID] = s
	}

	state := make(map[string]int, len(c.Steps)) // 0=unvisited 1=visiting 2=done
	resolved := make(map[string]map[string]bool, len(c.Steps))

	var visit func(Step) error
	visit = func(s Step) error {
		switch state[s.ID] {
		case 2:
			return nil
		case 1:
			return fmt.Errorf("Cycle detected in conduit steps involving %q", s.ID)
		}
		state[s.ID] = 1
		all := map[string]bool{}
		for _, dep := range s.Needs {
			if parent, ok := byID[dep]; ok {
				if err := visit(parent); err != nil {
					return err
				}
				all[dep] = true
				maps.Copy(all, resolved[dep])
			}
		}
		state[s.ID] = 2
		resolved[s.ID] = all
		return nil
	}

	for _, s := range c.Steps {
		if err := visit(s); err != nil {
			return nil, err
		}
	}

	return resolved, nil
}
