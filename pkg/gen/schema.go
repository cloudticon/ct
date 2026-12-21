// Package gen turns OpenAPI v3 schemas into TypeScript modules of typed
// resource() factories for the cloudticon/k8s library. It is pure: it reads
// nothing and writes nothing, and the same input always gives the same bytes.
package gen

import (
	"bytes"
	"encoding/json"
)

// Schema is the subset of an OpenAPI v3 schema the generator reads.
type Schema struct {
	Type                 string             `json:"type,omitempty"`
	Format               string             `json:"format,omitempty"`
	Enum                 []any              `json:"enum,omitempty"`
	Properties           map[string]*Schema `json:"properties,omitempty"`
	Required             []string           `json:"required,omitempty"`
	Items                *Schema            `json:"items,omitempty"`
	AdditionalProperties *Schema            `json:"additionalProperties,omitempty"`
	AllOf                []*Schema          `json:"allOf,omitempty"`
	OneOf                []*Schema          `json:"oneOf,omitempty"`
	Ref                  string             `json:"$ref,omitempty"`
	IntOrString          bool               `json:"x-kubernetes-int-or-string,omitempty"`
	PreserveUnknown      bool               `json:"x-kubernetes-preserve-unknown-fields,omitempty"`
	// Default is the raw default value, kept only to tell whether a
	// property has one; the generator never emits it.
	Default json.RawMessage `json:"default,omitempty"`
}

// hasDefault reports whether s has a default value (null is none).
func (s *Schema) hasDefault() bool {
	d := bytes.TrimSpace(s.Default)
	return len(d) > 0 && !bytes.Equal(d, []byte("null"))
}

// dropDefaultedRequired removes from every required list under s (nested
// objects, array items, additionalProperties, allOf and oneOf included) the
// properties whose schema has a default. The API server applies structural
// defaults before it validates, so such a field may be left out.
func dropDefaultedRequired(s *Schema) {
	if s == nil {
		return
	}
	if len(s.Required) > 0 {
		kept := s.Required[:0:0]
		for _, name := range s.Required {
			if p := s.Properties[name]; p != nil && p.hasDefault() {
				continue
			}
			kept = append(kept, name)
		}
		if len(kept) == 0 {
			kept = nil
		}
		s.Required = kept
	}
	for _, p := range s.Properties {
		dropDefaultedRequired(p)
	}
	dropDefaultedRequired(s.Items)
	dropDefaultedRequired(s.AdditionalProperties)
	for _, sub := range s.AllOf {
		dropDefaultedRequired(sub)
	}
	for _, sub := range s.OneOf {
		dropDefaultedRequired(sub)
	}
}

// UnmarshalJSON decodes a schema. additionalProperties may be a schema or a
// boolean: true means any value (an empty schema), false means none (nil).
// A bare boolean schema decodes as an empty schema.
func (s *Schema) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("true")) || bytes.Equal(trimmed, []byte("false")) {
		*s = Schema{}
		return nil
	}
	type plain Schema
	var raw struct {
		plain
		AdditionalProperties json.RawMessage `json:"additionalProperties,omitempty"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*s = Schema(raw.plain)
	s.AdditionalProperties = nil
	ap := bytes.TrimSpace(raw.AdditionalProperties)
	switch {
	case len(ap) == 0, bytes.Equal(ap, []byte("false")), bytes.Equal(ap, []byte("null")):
	case bytes.Equal(ap, []byte("true")):
		s.AdditionalProperties = &Schema{}
	default:
		var sub Schema
		if err := json.Unmarshal(ap, &sub); err != nil {
			return err
		}
		s.AdditionalProperties = &sub
	}
	return nil
}

// Kind is one resource kind to emit as a resource() factory.
type Kind struct {
	Group      string // "" for the core group
	Version    string
	Kind       string
	Scope      string // Namespaced or Cluster
	ShortNames []string
	Spec       *Schema
	TopLevel   *Schema
	Status     *Schema
}

// Resolver returns the schema a $ref points at. A nil Resolver resolves
// nothing: every $ref becomes z.unknown().
type Resolver func(ref string) (*Schema, bool)

// envelope lists the properties of a kind's object that are not topLevel.
var envelope = map[string]bool{
	"apiVersion": true,
	"kind":       true,
	"metadata":   true,
	"spec":       true,
	"status":     true,
}

// SplitObject splits the schema of a whole object into its spec, its
// topLevel properties (all but apiVersion, kind, metadata, spec and status,
// with their required list) and its status. Missing parts are nil.
func SplitObject(full *Schema) (spec, topLevel, status *Schema) {
	if full == nil {
		return nil, nil, nil
	}
	spec = full.Properties["spec"]
	status = full.Properties["status"]
	rest := map[string]*Schema{}
	for name, prop := range full.Properties {
		if !envelope[name] {
			rest[name] = prop
		}
	}
	if len(rest) == 0 {
		return spec, nil, status
	}
	var required []string
	for _, name := range full.Required {
		if _, ok := rest[name]; ok {
			required = append(required, name)
		}
	}
	return spec, &Schema{Type: "object", Properties: rest, Required: required}, status
}
