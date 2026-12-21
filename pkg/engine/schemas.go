package engine

import (
	"reflect"

	"github.com/cloudticon/ct/pkg/validate"
)

// schemaRegistry keeps the schemas that resource factories register through
// __ct_registerSchema(apiVersion, kind, schema), keyed by "apiVersion/kind".
// A nil value marks a kind whose factories registered different schemas.
type schemaRegistry map[string]map[string]any

// defineRegisterSchema defines the optional hook cloudticon/k8s calls from
// resource(). Bad arguments are ignored, and so are kinds of built-in
// groups (validated from Go types; checked before the schema is copied).
// The first registration of a key is kept; a later, different one marks the
// key as conflicting (nil) for good, so the result never depends on the
// order in which modules ran.
func defineRegisterSchema(h *JSHelper, reg schemaRegistry) {
	h.DefineFunc("__ct_registerSchema", func(args *Args) (interface{}, error) {
		apiVersion, ok1 := args.Raw(0).Export().(string)
		kind, ok2 := args.Raw(1).Export().(string)
		if !ok1 || !ok2 || apiVersion == "" || kind == "" || validate.BuiltinAPIVersion(apiVersion) {
			return nil, nil
		}
		key := apiVersion + "/" + kind
		stored, taken := reg[key]
		if taken && stored == nil {
			return nil, nil
		}
		schema, ok := unwrapProxy(args.Raw(2).Export()).(map[string]interface{})
		if !ok {
			return nil, nil
		}
		copied, err := copyValue(schema, map[uintptr]bool{})
		if err != nil {
			return nil, nil
		}
		next := copied.(map[string]interface{})
		switch {
		case !taken:
			reg[key] = next
		case !reflect.DeepEqual(stored, next):
			reg[key] = nil
		}
		return nil, nil
	})
}
