package dts

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGenerateValuesDts_Empty(t *testing.T) {
	result := Values(nil)
	assert.Equal(t, "interface CtValues {}\n", result)
}

func TestGenerateValuesDts_SortedKeys(t *testing.T) {
	values := map[string]interface{}{
		"zebra":  "z",
		"alpha":  "a",
		"middle": "m",
	}
	result := Values(values)
	alphaIdx := strings.Index(result, "alpha")
	middleIdx := strings.Index(result, "middle")
	zebraIdx := strings.Index(result, "zebra")
	assert.Less(t, alphaIdx, middleIdx)
	assert.Less(t, middleIdx, zebraIdx)
}

func TestGenerateGlobalsDts_WithoutOperator(t *testing.T) {
	result := Globals(false)
	assert.Contains(t, result, "declare const Values: CtValues")
	assert.Contains(t, result, "declare const Release")
	assert.Contains(t, result, "readonly name: string")
	assert.Contains(t, result, "readonly namespace: string")
	assert.Contains(t, result, `/// <reference path="./values.d.ts" />`)
	assert.NotContains(t, result, "getStatus")
	assert.NotContains(t, result, "setStatus")
	assert.NotContains(t, result, "Env")
}

func TestGenerateGlobalsDts_WithOperator(t *testing.T) {
	result := Globals(true)
	assert.Contains(t, result, "declare const Values: CtValues")
	assert.Contains(t, result, "declare const Release")
	assert.Contains(t, result, "declare function getStatus<T>(resource: T): any")
	assert.Contains(t, result, "declare function setStatus(cr: any, status: any): void")
	assert.Contains(t, result, "declare function fetch(url: string")
	assert.Contains(t, result, "method?: string")
	assert.Contains(t, result, "declare const log")
	assert.Contains(t, result, "info(...args: any[]): void")
	assert.Contains(t, result, "warn(...args: any[]): void")
	assert.Contains(t, result, "error(...args: any[]): void")
	assert.Contains(t, result, "declare const Env: Record<string, string>")
}

func TestGenerateDevDts_EmptyUnionsFallbackToNever(t *testing.T) {
	result := Dev(nil, nil)
	assert.Contains(t, result, "type CtResource = never;")
	assert.Contains(t, result, "type CtEnvKey = never;")
}

func TestGenerateValuesDts_QuotesNonIdentifierKeys(t *testing.T) {
	got := Values(map[string]interface{}{
		"annotations": map[string]interface{}{"nginx.ingress.kubernetes.io/rewrite-target": "/"},
		"my-key":      "x",
		"2fa":         true,
		"ok_key":      int64(1),
	})

	assert.Contains(t, got, `  "2fa": boolean;`)
	assert.Contains(t, got, `    "nginx.ingress.kubernetes.io/rewrite-target": string;`)
	assert.Contains(t, got, `  "my-key": string;`)
	assert.Contains(t, got, `  ok_key: number;`)
}

func TestGenerateDevDts_EnvAcceptsBooleanDefaults(t *testing.T) {
	got := Dev(nil, []string{"DEBUG"})

	assert.Contains(t, got, "declare function env(name: CtEnvKey, defaultValue: boolean): boolean;")
	assert.Contains(t, got, "declare function env(name: string, defaultValue: boolean): boolean;")
}

func TestInferTSType(t *testing.T) {
	tests := []struct {
		name     string
		value    interface{}
		expected string
	}{
		{"string", "hello", "string"},
		{"bool_true", true, "boolean"},
		{"bool_false", false, "boolean"},
		{"int64", int64(42), "number"},
		{"float64", 3.14, "number"},
		{"int", 7, "number"},
		{"nil", nil, "any"},
		{"empty_array", []interface{}{}, "any[]"},
		{"string_array", []interface{}{"a", "b"}, "string[]"},
		{"number_array", []interface{}{int64(1), int64(2)}, "number[]"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, inferTSType(tt.value, ""))
		})
	}
}
