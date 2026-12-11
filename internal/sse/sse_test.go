package sse

import (
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
)

type got struct {
	event, id, data, comment string
	isComment                bool
}

func readAll(t testing.TB, r io.Reader) ([]got, error) {
	t.Helper()
	sr := NewReader(r)
	var out []got
	for {
		e, err := sr.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		out = append(out, got{e.Event, e.ID, string(e.Data), string(e.Comment), e.IsComment()})
	}
}

func TestReader(t *testing.T) {
	in := ": OPENROUTER PROCESSING\n\n" +
		"data: {\"a\":1}\n\n" +
		"event: ping\r\nid: 7\r\ndata: x\r\ndata: y\r\n\r\n" +
		"data:nospace\r\r" +
		"retry: 100\nfoo: bar\ndata: z\n\n" +
		"data: [DONE]" // no trailing blank line
	want := []got{
		{comment: "OPENROUTER PROCESSING", isComment: true},
		{data: `{"a":1}`},
		{event: "ping", id: "7", data: "x\ny"},
		{data: "nospace"},
		{data: "z"},
		{data: "[DONE]"},
	}
	// One byte per read proves events split across reads are reassembled.
	for name, r := range map[string]io.Reader{
		"whole":    strings.NewReader(in),
		"bytewise": iotest.OneByteReader(strings.NewReader(in)),
	} {
		t.Run(name, func(t *testing.T) {
			out, err := readAll(t, r)
			if err != nil {
				t.Fatal(err)
			}
			if len(out) != len(want) {
				t.Fatalf("got %d events: %+v", len(out), out)
			}
			for i := range want {
				if out[i] != want[i] {
					t.Errorf("event %d: got %+v want %+v", i, out[i], want[i])
				}
			}
		})
	}
}

func TestReaderLineTooLong(t *testing.T) {
	big := "data: " + strings.Repeat("a", MaxLineBytes+1) + "\n\n"
	_, err := readAll(t, strings.NewReader(big))
	if !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("want ErrLineTooLong, got %v", err)
	}
}

func TestWriterRoundTrip(t *testing.T) {
	rec := httptest.NewRecorder()
	w := NewWriter(rec)
	_ = w.Comment([]byte("keep\nalive"))
	_ = w.Data([]byte("line1\nline2"))
	_ = w.Event(&Event{Event: "error", ID: "1", Data: []byte(`{"e":1}`)})
	out, err := readAll(t, rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	want := []got{
		{comment: "keepalive", isComment: true},
		{data: "line1\nline2"},
		{event: "error", id: "1", data: `{"e":1}`},
	}
	if len(out) != len(want) {
		t.Fatalf("got %+v", out)
	}
	for i := range want {
		if out[i] != want[i] {
			t.Errorf("event %d: got %+v want %+v", i, out[i], want[i])
		}
	}
	if !rec.Flushed {
		t.Error("writer did not flush")
	}
}

// FuzzReader checks that the reader never panics and that anything it reads
// survives a write/read round trip unchanged.
func FuzzReader(f *testing.F) {
	for _, s := range []string{
		"data: x\n\n", ": c\n\ndata: a\ndata: b\r\n\r\n", "event: e\rid: 1\rdata\r\r", "data: [DONE]",
		"\n\n\n", ":\n", "id: a\x00b\ndata: q\n\n",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		first, err := readAll(t, strings.NewReader(in))
		if err != nil {
			return
		}
		rec := httptest.NewRecorder()
		w := NewWriter(rec)
		for _, g := range first {
			if g.isComment {
				continue // comments are not round-tripped byte for byte
			}
			if strings.ContainsAny(g.event+g.id, "\r\n") {
				return
			}
			if err := w.Event(&Event{Event: g.event, ID: g.id, Data: []byte(g.data)}); err != nil {
				t.Fatal(err)
			}
		}
		second, err := readAll(t, rec.Body)
		if err != nil {
			t.Fatal(err)
		}
		var want []got
		for _, g := range first {
			if !g.isComment {
				want = append(want, g)
			}
		}
		if len(second) != len(want) {
			t.Fatalf("round trip: %d events, want %d\nin=%q", len(second), len(want), in)
		}
		for i := range want {
			// "\r" inside data is a line break on re-read; normalise for comparison.
			a := strings.ReplaceAll(second[i].data, "\r", "\n")
			b := strings.ReplaceAll(want[i].data, "\r", "\n")
			if a != b || second[i].event != want[i].event || second[i].id != want[i].id {
				t.Fatalf("round trip mismatch at %d: %+v vs %+v (in=%q)", i, second[i], want[i], in)
			}
		}
	})
}
