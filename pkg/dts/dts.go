// Package dts generates the TypeScript declaration files (values.d.ts,
// globals.d.ts, dev.d.ts) that describe the globals ct injects into main.ct.
package dts

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/cloudticon/ct/pkg/engine"
)

// Values renders the CtValues interface inferred from a values map.
func Values(values map[string]interface{}) string {
	if len(values) == 0 {
		return "interface CtValues {}\n"
	}
	var buf strings.Builder
	buf.WriteString("interface CtValues {\n")
	writeObjectFields(&buf, values, "  ")
	buf.WriteString("}\n")
	return buf.String()
}

func writeObjectFields(buf *strings.Builder, obj map[string]interface{}, indent string) {
	for _, k := range sortedKeys(obj) {
		fmt.Fprintf(buf, "%s%s: %s;\n", indent, tsPropertyName(k), inferTSType(obj[k], indent))
	}
}

// tsPropertyName quotes keys that aren't identifiers, e.g. annotation keys
// like "nginx.ingress.kubernetes.io/rewrite-target".
func tsPropertyName(key string) string {
	if engine.IsValidJSIdentifier(key) {
		return key
	}
	return strconv.Quote(key)
}

func inferTSType(v interface{}, indent string) string {
	switch val := v.(type) {
	case string:
		return "string"
	case bool:
		return "boolean"
	case int64, float64, int:
		return "number"
	case map[string]interface{}:
		var buf strings.Builder
		buf.WriteString("{\n")
		writeObjectFields(&buf, val, indent+"  ")
		buf.WriteString(indent + "}")
		return buf.String()
	case []interface{}:
		if len(val) == 0 {
			return "any[]"
		}
		elemType := inferTSType(val[0], indent)
		return elemType + "[]"
	default:
		return "any"
	}
}

func sortedKeys(m map[string]interface{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Globals renders globals.d.ts: Values, Release and, for operators, the operator functions.
func Globals(operator bool) string {
	var buf strings.Builder
	buf.WriteString("/// <reference path=\"./values.d.ts\" />\n\n")
	buf.WriteString("declare const Values: CtValues;\n")
	buf.WriteString("declare const Release: {\n")
	buf.WriteString("  readonly name: string;\n")
	buf.WriteString("  readonly namespace: string;\n")
	buf.WriteString("};\n")
	buf.WriteString(HashedNameDecl)

	if operator {
		buf.WriteString("\ndeclare function getStatus<T>(resource: T): any;\n")
		buf.WriteString("declare function setStatus(cr: any, status: any): void;\n")
		buf.WriteString("declare function fetch(url: string, opts?: {\n")
		buf.WriteString("  method?: string;\n")
		buf.WriteString("  headers?: Record<string, string>;\n")
		buf.WriteString("  body?: string;\n")
		buf.WriteString("  timeout?: string;\n")
		buf.WriteString("}): { status: number; body: string; headers: Record<string, string> };\n")
		buf.WriteString("declare const log: {\n")
		buf.WriteString("  info(...args: any[]): void;\n")
		buf.WriteString("  warn(...args: any[]): void;\n")
		buf.WriteString("  error(...args: any[]): void;\n")
		buf.WriteString("};\n")
		buf.WriteString("declare const Env: Record<string, string>;\n")
	}

	return buf.String()
}

// Dev renders dev.d.ts for dev.ct: the dev functions typed with resource and env key unions.
func Dev(resourceNames, envKeys []string) string {
	var buf strings.Builder
	buf.WriteString("/// <reference path=\"./values.d.ts\" />\n\n")
	writeStringLiteralUnion(&buf, "CtResource", resourceNames, "never")
	buf.WriteString("\n")
	writeStringLiteralUnion(&buf, "CtEnvKey", envKeys, "never")
	buf.WriteString("\n")

	buf.WriteString("interface SyncRule {\n")
	buf.WriteString("  from: string;\n")
	buf.WriteString("  to: string;\n")
	buf.WriteString("  exclude?: string[];\n")
	buf.WriteString("  polling?: boolean;\n")
	buf.WriteString("}\n\n")

	buf.WriteString("interface EnvVar {\n")
	buf.WriteString("  name: string;\n")
	buf.WriteString("  value: string;\n")
	buf.WriteString("}\n\n")

	buf.WriteString("interface DevConfig {\n")
	buf.WriteString("  sync?: SyncRule[];\n")
	buf.WriteString("  ports?: (number | [number, number])[];\n")
	buf.WriteString("  terminal?: string;\n")
	buf.WriteString("  probes?: boolean;\n")
	buf.WriteString("  replicas?: number;\n")
	buf.WriteString("  env?: EnvVar[];\n")
	buf.WriteString("  workingDir?: string;\n")
	buf.WriteString("  image?: string;\n")
	buf.WriteString("  command?: string[];\n")
	buf.WriteString("  container?: string;\n")
	buf.WriteString("}\n\n")

	buf.WriteString("interface DevConfigWithSelector extends DevConfig {\n")
	buf.WriteString("  selector: Record<string, string>;\n")
	buf.WriteString("}\n\n")

	buf.WriteString("type DeepPartial<T> = {\n")
	buf.WriteString("  [K in keyof T]?: T[K] extends object ? DeepPartial<T[K]> : T[K];\n")
	buf.WriteString("};\n\n")

	buf.WriteString("declare function config(opts: {\n")
	buf.WriteString("  namespace: string;\n")
	buf.WriteString("  values?: DeepPartial<CtValues>;\n")
	buf.WriteString("}): void;\n\n")

	buf.WriteString("declare function dev(name: CtResource, config: DevConfig): void;\n")
	buf.WriteString("declare function dev(name: string, config: DevConfigWithSelector): void;\n\n")

	buf.WriteString("declare function prompt(question: string): string;\n\n")

	buf.WriteString("declare function env(name: CtEnvKey): string;\n")
	buf.WriteString("declare function env(name: CtEnvKey, defaultValue: number): number;\n")
	buf.WriteString("declare function env(name: CtEnvKey, defaultValue: boolean): boolean;\n")
	buf.WriteString("declare function env(name: CtEnvKey, defaultValue: string): string;\n")
	buf.WriteString("declare function env(name: string): string;\n")
	buf.WriteString("declare function env(name: string, defaultValue: number): number;\n")
	buf.WriteString("declare function env(name: string, defaultValue: boolean): boolean;\n")
	buf.WriteString("declare function env(name: string, defaultValue: string): string;\n")

	return buf.String()
}

func writeStringLiteralUnion(buf *strings.Builder, typeName string, values []string, fallback string) {
	buf.WriteString("type ")
	buf.WriteString(typeName)
	buf.WriteString(" = ")
	if len(values) == 0 {
		buf.WriteString(fallback)
		buf.WriteString(";\n")
		return
	}
	for i, v := range values {
		if i > 0 {
			buf.WriteString(" | ")
		}
		fmt.Fprintf(buf, "%q", v)
	}
	buf.WriteString(";\n")
}

// HashedNameDecl declares the hashedName runtime global, for globals.d.ts and
// the content mapper's prelude.
const HashedNameDecl = "/** name plus kustomize's configMapGenerator suffix for this content: a changed ConfigMap gets a new name and its pods roll. */\n" +
	"declare function hashedName(name: string, data?: Record<string, string>, binaryData?: Record<string, string>): string;\n"
