package engine_test

import (
	"testing"

	"github.com/cloudticon/ct/pkg/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The expected names come from `kustomize build` (v5.7.1) on the same
// configMapGenerator input, so a ConfigMap moved from kustomize to ct keeps
// its name and no pod restarts.
func TestConfigMapHashName_MatchesKustomize(t *testing.T) {
	tests := []struct {
		name       string
		cmName     string
		data       map[string]string
		binaryData map[string]string
		want       string
	}{
		{
			name:   "literals",
			cmName: "quokka-env",
			data: map[string]string{
				"LOG_LEVEL":             "info",
				"PUBLIC_URL":            "https://quokka.krs2k.dev",
				"DEPLOYMENT_ENV":        "prod",
				"S3_PREFIX":             "quokka-prod/",
				"TRUSTED_GATEWAY_CIDRS": "10.42.0.0/16",
				"TRUSTED_EDGE_CIDRS":    "10.42.0.0/16",
			},
			want: "quokka-env-69fkffhc5k",
		},
		{name: "empty", cmName: "empty", want: "empty-6ct58987ht"},
		{
			name:       "binary data",
			cmName:     "mixed",
			data:       map[string]string{"a": "1", "b": "two words"},
			binaryData: map[string]string{"blob.bin": "AAH/"},
			want:       "mixed-c2fb6d5k2k",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := engine.ConfigMapHashName(tt.cmName, tt.data, tt.binaryData)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestExecute_HashedNameGlobal(t *testing.T) {
	js := `
		const data = { b: "two words", a: "1" };
		const name = hashedName("mixed", data, { "blob.bin": "AAH/" });
		globalThis.__ct_resources.push({
			apiVersion: "v1", kind: "ConfigMap", metadata: { name }, data,
			binaryData: { "blob.bin": "AAH/" },
		});
		globalThis.__ct_resources.push({
			apiVersion: "v1", kind: "ConfigMap", metadata: { name: hashedName("empty") },
		});
	`
	resources, err := engine.Execute(engine.ExecuteOpts{JSCode: js, Namespace: "ns"})
	require.NoError(t, err)
	require.Len(t, resources, 2)
	assert.Equal(t, "mixed-c2fb6d5k2k", resources[0]["metadata"].(map[string]interface{})["name"])
	assert.Equal(t, "empty-6ct58987ht", resources[1]["metadata"].(map[string]interface{})["name"])
}

func TestExecute_HashedNameRejectsNonStringValues(t *testing.T) {
	_, err := engine.Execute(engine.ExecuteOpts{JSCode: `hashedName("x", { port: 3000 });`})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "hashedName")
	assert.Contains(t, err.Error(), "port")
}

// Values objects are guarded (reads of undeclared keys fail), not plain maps;
// passing one straight from the values file is the common case.
func TestExecute_HashedNameAcceptsValuesObject(t *testing.T) {
	js := `
		globalThis.__ct_resources.push({
			apiVersion: "v1", kind: "ConfigMap", metadata: { name: hashedName("mixed", Values.env, Values.bin) },
		});
	`
	resources, err := engine.Execute(engine.ExecuteOpts{
		JSCode: js,
		Values: map[string]interface{}{
			"env": map[string]interface{}{"a": "1", "b": "two words"},
			"bin": map[string]interface{}{"blob.bin": "AAH/"},
		},
	})
	require.NoError(t, err)
	require.Len(t, resources, 1)
	assert.Equal(t, "mixed-c2fb6d5k2k", resources[0]["metadata"].(map[string]interface{})["name"])
}
