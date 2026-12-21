package rendercontract_test

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/rendercontract"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func samplePayload() rendercontract.Payload {
	return rendercontract.Payload{
		Contract: 1,
		CT:       "v0.1.0-beta.1",
		OK:       false,
		Files: []rendercontract.File{
			{Name: "b.yaml", Content: "kind: B\n"},
			{Name: "a.yaml", Content: "kind: A\n"},
		},
		Diagnostics: diag.List{{Code: diag.CodeValues, Message: "bad values"}},
	}
}

func encode(t *testing.T, p rendercontract.Payload) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, rendercontract.Encode(&buf, p))
	return buf.String()
}

func TestEncodeDecodeRoundTrip(t *testing.T) {
	got, err := rendercontract.Decode([]byte(encode(t, samplePayload())))
	require.NoError(t, err)
	want := samplePayload()
	want.Files = []rendercontract.File{want.Files[1], want.Files[0]} // sorted by name
	assert.Equal(t, want, got)
}

func TestEncodeEmptyDiagnosticsIsArray(t *testing.T) {
	p := rendercontract.Payload{Contract: 1, OK: true}
	got, err := rendercontract.Decode([]byte(encode(t, p)))
	require.NoError(t, err)
	assert.NotNil(t, got.Diagnostics)
	b, err := json.Marshal(got)
	require.NoError(t, err)
	assert.Contains(t, string(b), `"diagnostics":[]`)
}

func TestEncodeDeterministic(t *testing.T) {
	assert.Equal(t, encode(t, samplePayload()), encode(t, samplePayload()))
}

func TestEncodeLineWidth(t *testing.T) {
	p := samplePayload()
	rng := rand.New(rand.NewSource(7))
	b := make([]byte, 100000)
	rng.Read(b)
	p.Files = append(p.Files, rendercontract.File{Name: "big", Content: string(bytes.ToValidUTF8(b, []byte("x")))})
	out := encode(t, p)
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	require.Greater(t, len(lines), 3)
	for _, l := range lines[1 : len(lines)-1] {
		assert.LessOrEqual(t, len(l), rendercontract.LineWidth)
	}
	_, err := rendercontract.Decode([]byte(out))
	require.NoError(t, err)
}

func TestDecodeIgnoresNoise(t *testing.T) {
	log := "starting\nwarn: something\n" + encode(t, samplePayload()) + "trailing stderr\n"
	got, err := rendercontract.Decode([]byte(log))
	require.NoError(t, err)
	assert.Equal(t, "v0.1.0-beta.1", got.CT)
}

func TestDecodeUsesLastEnvelope(t *testing.T) {
	first := samplePayload()
	first.CT = "first"
	second := samplePayload()
	second.CT = "second"
	got, err := rendercontract.Decode([]byte(encode(t, first) + "noise\n" + encode(t, second)))
	require.NoError(t, err)
	assert.Equal(t, "second", got.CT)
}

func TestDecodeTruncated(t *testing.T) {
	out := encode(t, samplePayload())
	noEnd := strings.TrimSuffix(out, "CT-RESULT 1 END\n")
	_, err := rendercontract.Decode([]byte(noEnd))
	assert.ErrorIs(t, err, rendercontract.ErrTruncated)

	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	last := len(lines) - 2
	lines[last] = lines[last][:len(lines[last])/2]
	_, err = rendercontract.Decode([]byte(strings.Join(lines, "\n") + "\n"))
	require.Error(t, err)
	assert.True(t, err == rendercontract.ErrTruncated || err == rendercontract.ErrChecksum, "got %v", err)
}

func TestDecodeChecksum(t *testing.T) {
	out := encode(t, samplePayload())
	i := strings.Index(out, "sha256=") + len("sha256=")
	c := byte('0')
	if out[i] == '0' {
		c = '1'
	}
	bad := out[:i] + string(c) + out[i+1:]
	_, err := rendercontract.Decode([]byte(bad))
	assert.ErrorIs(t, err, rendercontract.ErrChecksum)
}

func TestDecodeUnsupported(t *testing.T) {
	var ue *rendercontract.UnsupportedError
	_, err := rendercontract.Decode([]byte("CT-RESULT 2 BEGIN sha256=00 bytes=1\nAAAA\nCT-RESULT 2 END\n"))
	require.ErrorAs(t, err, &ue)
	assert.Equal(t, 2, ue.Version)
}

func TestDecodeNone(t *testing.T) {
	_, err := rendercontract.Decode([]byte("just logs\nnothing here\n"))
	assert.ErrorIs(t, err, rendercontract.ErrNoEnvelope)
	_, err = rendercontract.Decode(nil)
	assert.ErrorIs(t, err, rendercontract.ErrNoEnvelope)
}

func TestEncodeTooLarge(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	// Hex digits carry 4 bits per byte, so 10 MiB stays above 4 MiB after gzip.
	const hex = "0123456789abcdef"
	h := make([]byte, 10<<20)
	for i := range h {
		h[i] = hex[rng.Intn(16)]
	}
	p := rendercontract.Payload{Contract: 1, Files: []rendercontract.File{{Name: "x", Content: string(h)}}}
	var buf bytes.Buffer
	err := rendercontract.Encode(&buf, p)
	var tl *rendercontract.TooLargeError
	require.ErrorAs(t, err, &tl)
	assert.Greater(t, tl.Bytes, rendercontract.MaxPayloadBytes)
	assert.Zero(t, buf.Len(), "nothing is written when the payload is too large")
}

func TestArgsArgv(t *testing.T) {
	a := rendercontract.Args{ReleaseName: "app", Namespace: "prod", ValuesFile: rendercontract.ValuesFile}
	assert.Equal(t, []string{"--contract", "1", "--release-name", "app", "--namespace", "prod", "--values", "/ct/values/values.yaml"}, a.Argv())
	a.PackageRef = "ghcr.io/acme/app:1.0"
	assert.Equal(t, []string{"--contract", "1", "--release-name", "app", "--namespace", "prod", "--values", "/ct/values/values.yaml", "--package-ref", "ghcr.io/acme/app:1.0"}, a.Argv())
}

func TestDecodeDeclaredBytesTooLarge(t *testing.T) {
	out := encode(t, samplePayload())
	i := strings.Index(out, "bytes=")
	j := strings.Index(out[i:], "\n")
	bad := out[:i] + "bytes=99999999999999" + out[i+j:]
	_, err := rendercontract.Decode([]byte(bad))
	assert.ErrorIs(t, err, rendercontract.ErrOversize)
}

func TestDecodeDeclaredBytesLargerThanActual(t *testing.T) {
	out := encode(t, samplePayload())
	i := strings.Index(out, "bytes=")
	j := strings.Index(out[i:], "\n")
	bad := out[:i] + "bytes=50000000" + out[i+j:]
	_, err := rendercontract.Decode([]byte(bad))
	assert.ErrorIs(t, err, rendercontract.ErrChecksum)
}

func TestDecodeOversizedCompressedBody(t *testing.T) {
	line := strings.Repeat("A", rendercontract.LineWidth)
	var b strings.Builder
	b.WriteString("CT-RESULT 1 BEGIN sha256=00 bytes=10\n")
	for i := 0; i < 1600; i++ { // ~6.5 MB of base64
		b.WriteString(line + "\n")
	}
	b.WriteString("CT-RESULT 1 END\n")
	_, err := rendercontract.Decode([]byte(b.String()))
	assert.ErrorIs(t, err, rendercontract.ErrOversize)
}

func TestDecodeGzipBomb(t *testing.T) {
	// 200 MiB of zeros gzips to ~200 KiB, far below the compressed cap.
	var zb bytes.Buffer
	zw := gzip.NewWriter(&zb)
	chunk := make([]byte, 1<<20)
	for i := 0; i < 200; i++ {
		_, _ = zw.Write(chunk)
	}
	require.NoError(t, zw.Close())
	enc := base64.StdEncoding.EncodeToString(zb.Bytes())
	log := fmt.Sprintf("CT-RESULT 1 BEGIN sha256=00 bytes=%d\n%s\nCT-RESULT 1 END\n", rendercontract.MaxRawBytes, enc)
	_, err := rendercontract.Decode([]byte(log))
	assert.ErrorIs(t, err, rendercontract.ErrChecksum, "decompression stops at the declared size")
}
