package engine

// schemaRegistry keeps the schemas that resource factories register through
// __ct_registerSchema(apiVersion, kind, schema), keyed by "apiVersion/kind".
type schemaRegistry map[string]map[string]any

// defineRegisterSchema defines the optional hook cloudticon/k8s calls from
// resource(). The first registration of a key wins; bad arguments are ignored.
func defineRegisterSchema(h *JSHelper, reg schemaRegistry) {
	h.DefineFunc("__ct_registerSchema", func(args *Args) (interface{}, error) {
		apiVersion, ok1 := args.Raw(0).Export().(string)
		kind, ok2 := args.Raw(1).Export().(string)
		if !ok1 || !ok2 || apiVersion == "" || kind == "" {
			return nil, nil
		}
		key := apiVersion + "/" + kind
		if _, taken := reg[key]; taken {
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
		reg[key] = copied.(map[string]interface{})
		return nil, nil
	})
}
