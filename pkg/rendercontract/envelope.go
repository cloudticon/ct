package rendercontract

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/cloudticon/ct/pkg/diag"
)

const (
	beginPrefix = "CT-RESULT "
	endLine     = "CT-RESULT 1 END"
)

var (
	// ErrNoEnvelope: the log holds no CT-RESULT envelope.
	ErrNoEnvelope = errors.New("render contract: no CT-RESULT envelope in the output")
	// ErrTruncated: the envelope has no END line or fewer bytes than declared.
	ErrTruncated = errors.New("render contract: envelope is truncated")
	// ErrOversize: the envelope declares or holds more data than the
	// contract allows (compressed above MaxPayloadBytes, or raw above MaxRawBytes).
	ErrOversize = errors.New("render contract: envelope exceeds the size limits")
	// ErrChecksum: the payload does not match the declared sha256 or size.
	ErrChecksum = errors.New("render contract: envelope checksum mismatch")
)

// MaxRawBytes caps the decompressed JSON payload Decode accepts, whatever
// bytes= declares. The log is untrusted input: 64 MiB is 16x the compressed
// limit (JSON of manifests compresses well beyond that) yet small enough for
// the controller to hold safely.
const MaxRawBytes = 64 << 20

// TooLargeError: the gzip-compressed payload exceeds MaxPayloadBytes.
type TooLargeError struct{ Bytes int }

func (e *TooLargeError) Error() string {
	return fmt.Sprintf("render output is %d bytes after gzip, the limit is %d", e.Bytes, MaxPayloadBytes)
}

// UnsupportedError: the envelope declares a contract version this code
// does not read.
type UnsupportedError struct{ Version int }

func (e *UnsupportedError) Error() string {
	return fmt.Sprintf("render contract: unsupported version %d (this build reads %d)", e.Version, Version)
}

// Encode writes the envelope for p to w. The output is deterministic.
func Encode(w io.Writer, p Payload) error {
	p.Files = append([]File{}, p.Files...)
	sort.SliceStable(p.Files, func(i, j int) bool { return p.Files[i].Name < p.Files[j].Name })
	if p.Diagnostics == nil {
		p.Diagnostics = diag.List{}
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(raw)

	var zbuf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&zbuf, gzip.BestCompression)
	if err != nil {
		return err
	}
	if _, err := zw.Write(raw); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	if zbuf.Len() > MaxPayloadBytes {
		return &TooLargeError{Bytes: zbuf.Len()}
	}

	enc := base64.StdEncoding.EncodeToString(zbuf.Bytes())
	var out strings.Builder
	fmt.Fprintf(&out, "CT-RESULT %d BEGIN sha256=%s bytes=%d\n", Version, hex.EncodeToString(sum[:]), len(raw))
	for len(enc) > 0 {
		n := LineWidth
		if n > len(enc) {
			n = len(enc)
		}
		out.WriteString(enc[:n])
		out.WriteByte('\n')
		enc = enc[n:]
	}
	out.WriteString(endLine + "\n")
	_, err = io.WriteString(w, out.String())
	return err
}

// Decode finds the last BEGIN/END pair in log and returns its payload.
// Lines outside the envelope are ignored.
func Decode(log []byte) (Payload, error) {
	lines := strings.Split(string(log), "\n")
	begin := -1
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimRight(l, "\r"), beginPrefix) && strings.Contains(l, " BEGIN") {
			begin = i
		}
	}
	if begin < 0 {
		return Payload{}, ErrNoEnvelope
	}
	fields := strings.Fields(lines[begin])
	// CT-RESULT <v> BEGIN sha256=<hex> bytes=<n>
	version, err := strconv.Atoi(fields[1])
	if err != nil || len(fields) < 3 || fields[2] != "BEGIN" {
		return Payload{}, ErrNoEnvelope
	}
	if version != Version {
		return Payload{}, &UnsupportedError{Version: version}
	}
	var wantSum string
	wantBytes := -1
	for _, f := range fields[3:] {
		switch {
		case strings.HasPrefix(f, "sha256="):
			wantSum = strings.TrimPrefix(f, "sha256=")
		case strings.HasPrefix(f, "bytes="):
			if n, err := strconv.Atoi(strings.TrimPrefix(f, "bytes=")); err == nil {
				wantBytes = n
			}
		}
	}
	if wantSum == "" || wantBytes < 0 {
		return Payload{}, ErrChecksum
	}
	if wantBytes > MaxRawBytes {
		return Payload{}, ErrOversize
	}
	maxEnc := base64.StdEncoding.EncodedLen(MaxPayloadBytes)

	var enc strings.Builder
	ended := false
	for _, l := range lines[begin+1:] {
		l = strings.TrimRight(l, "\r")
		if l == endLine {
			ended = true
			break
		}
		if enc.Len()+len(l) > maxEnc {
			return Payload{}, ErrOversize
		}
		enc.WriteString(l)
	}
	if !ended {
		return Payload{}, ErrTruncated
	}
	zdata, err := base64.StdEncoding.DecodeString(enc.String())
	if err != nil {
		return Payload{}, ErrTruncated
	}
	zr, err := gzip.NewReader(bytes.NewReader(zdata))
	if err != nil {
		return Payload{}, ErrTruncated
	}
	raw, err := io.ReadAll(io.LimitReader(zr, int64(wantBytes)+1))
	if err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return Payload{}, ErrTruncated
		}
		return Payload{}, ErrChecksum
	}
	sum := sha256.Sum256(raw)
	if len(raw) != wantBytes || hex.EncodeToString(sum[:]) != wantSum {
		return Payload{}, ErrChecksum
	}
	var p Payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return Payload{}, fmt.Errorf("render contract: invalid payload: %w", err)
	}
	if p.Diagnostics == nil {
		p.Diagnostics = diag.List{}
	}
	return p, nil
}
