package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/dop251/goja"
)

// ConfigMapHashName returns name with the suffix kustomize's
// configMapGenerator appends: "-" plus 10 characters derived from a sha256 of
// the ConfigMap's content. A ConfigMap whose content changes gets a new name,
// so the pods that reference it roll; the same content gives the same name as
// kustomize, so moving a generator to ct keeps the object (and the pods).
//
// It reproduces kustomize's hasher (api/hasher, v0.20) exactly, quirks
// included: its lookup of "metadata/name" never matches, so the hashed name is
// always empty, and a ConfigMap without data hashes data as "".
func ConfigMapHashName(name string, data, binaryData map[string]string) (string, error) {
	m := map[string]interface{}{"kind": "ConfigMap", "name": "", "data": ""}
	if len(data) > 0 {
		m["data"] = data
	}
	if len(binaryData) > 0 {
		m["binaryData"] = binaryData
	}
	encoded, err := json.Marshal(m) // map keys are sorted, as in kustomize
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return name + "-" + kustomizeEncode(hex.EncodeToString(sum[:])), nil
}

// kustomizeEncode maps the first 10 hex characters as kustomize does, swapping
// the characters that could spell words or look alike.
func kustomizeEncode(hexSum string) string {
	enc := []rune(hexSum[:10])
	for i, r := range enc {
		switch r {
		case '0':
			enc[i] = 'g'
		case '1':
			enc[i] = 'h'
		case '3':
			enc[i] = 'k'
		case 'a':
			enc[i] = 'm'
		case 'e':
			enc[i] = 't'
		}
	}
	return string(enc)
}

// defineHashedName registers hashedName(name, data?, binaryData?) for scripts.
func defineHashedName(h *JSHelper) {
	h.DefineFunc("hashedName", func(args *Args) (interface{}, error) {
		if !args.HasArg(0) || args.String(0) == "" {
			return nil, fmt.Errorf("the first argument is the ConfigMap's base name")
		}
		data, err := stringMapArg(args, 1, "data")
		if err != nil {
			return nil, err
		}
		binaryData, err := stringMapArg(args, 2, "binaryData")
		if err != nil {
			return nil, err
		}
		return ConfigMapHashName(args.String(0), data, binaryData)
	})
}

// stringMapArg reads an optional object argument whose values must all be
// strings, as in a ConfigMap; a number or boolean is an error, not a silent
// conversion, so the hash always matches what the API server stores. It walks
// the object's own keys instead of exporting it, so a guarded Values object
// (a Proxy) works too.
func stringMapArg(args *Args, idx int, what string) (map[string]string, error) {
	if !args.HasArg(idx) {
		return nil, nil
	}
	v := args.Raw(idx)
	if _, isObj := v.(*goja.Object); !isObj {
		return nil, fmt.Errorf("%s must be an object of strings, got %s", what, v.ExportType())
	}
	obj := v.ToObject(args.vm)
	keys := obj.Keys()
	sort.Strings(keys)
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		val := obj.Get(k).Export()
		s, ok := val.(string)
		if !ok {
			return nil, fmt.Errorf("%s.%s is %T, not a string; ConfigMap values are strings (use String(...))", what, k, val)
		}
		out[k] = s
	}
	return out, nil
}
