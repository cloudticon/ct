package mapper

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestReadWriteMessage_RoundTrip(t *testing.T) {
	var buf bytes.Buffer
	first := Request{JSONRPC: "2.0", ID: json.RawMessage(`"api1"`), Method: "initialize", Params: json.RawMessage(`{"a":"żółw"}`)}
	second := Response{JSONRPC: "2.0", ID: json.RawMessage(`7`), Result: map[string]int{"n": 1}}
	if err := WriteMessage(&buf, first); err != nil {
		t.Fatal(err)
	}
	if err := WriteMessage(&buf, second); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(buf.String(), "Content-Length: ") {
		t.Fatalf("missing header: %q", buf.String())
	}

	// OneByteReader splits every message across many reads.
	r := bufio.NewReader(iotest.OneByteReader(&buf))
	body, err := ReadMessage(r)
	if err != nil {
		t.Fatal(err)
	}
	var gotReq Request
	if err := json.Unmarshal(body, &gotReq); err != nil {
		t.Fatal(err)
	}
	if gotReq.Method != "initialize" || string(gotReq.ID) != `"api1"` || string(gotReq.Params) != `{"a":"żółw"}` {
		t.Fatalf("request = %+v", gotReq)
	}
	body, err = ReadMessage(r)
	if err != nil {
		t.Fatal(err)
	}
	var gotResp Response
	if err := json.Unmarshal(body, &gotResp); err != nil {
		t.Fatal(err)
	}
	if string(gotResp.ID) != `7` {
		t.Fatalf("response = %+v", gotResp)
	}
	if _, err := ReadMessage(r); !errors.Is(err, io.EOF) {
		t.Fatalf("want io.EOF at end, got %v", err)
	}
}

func TestReadMessage_Headers(t *testing.T) {
	in := "content-type: application/vscode-jsonrpc; charset=utf-8\r\nCONTENT-LENGTH: 2\r\n\r\n{}"
	body, err := ReadMessage(bufio.NewReader(strings.NewReader(in)))
	if err != nil || string(body) != "{}" {
		t.Fatalf("body=%q err=%v", body, err)
	}
}

func TestReadMessage_BadHeader(t *testing.T) {
	cases := map[string]string{
		"no content-length": "Content-Type: x\r\n\r\n{}",
		"not a number":      "Content-Length: abc\r\n\r\n{}",
		"negative":          "Content-Length: -1\r\n\r\n",
		"no colon":          "garbage\r\n\r\n",
		"truncated body":    "Content-Length: 10\r\n\r\n{}",
		"truncated header":  "Content-Length: 2\r\n",
		"too large":         "Content-Length: 99999999999\r\n\r\n",
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			body, err := ReadMessage(bufio.NewReader(strings.NewReader(in)))
			if err == nil {
				t.Fatalf("want error, got body %q", body)
			}
		})
	}
}

func TestResponse_AlwaysHasResult(t *testing.T) {
	b, _ := json.Marshal(Response{JSONRPC: "2.0", ID: json.RawMessage(`"api2"`)})
	if got, want := string(b), `{"jsonrpc":"2.0","id":"api2","result":null}`; got != want {
		t.Fatalf("got %s want %s", b, want)
	}
	b, _ = json.Marshal(Response{JSONRPC: "2.0", ID: json.RawMessage(`1`), Error: &ResponseError{Code: -32601, Message: "no"}})
	if got, want := string(b), `{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"no"}}`; got != want {
		t.Fatalf("got %s want %s", b, want)
	}
}

func TestTransformResult_JSONNames(t *testing.T) {
	b, err := json.Marshal(TransformResult{
		Text: "x", Extension: ".ts",
		Mappings:    [][]int{{0, 1, 0, 1, 0}},
		Diagnostics: []Diagnostic{{MessageText: "m", Start: 0, Length: 0, Code: 99001}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"text":"x","extension":".ts","mappings":[[0,1,0,1,0]],"diagnostics":[{"messageText":"m","start":0,"length":0,"code":99001}]}`
	if string(b) != want {
		t.Fatalf("got %s want %s", b, want)
	}
	b, _ = json.Marshal(OpenProjectResult{})
	if string(b) != `{}` {
		t.Fatalf("empty open result = %s", b)
	}
}
