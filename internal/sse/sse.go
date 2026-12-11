// Package sse reads and writes Server-Sent Events.
//
// The reader is line-buffered: an event may arrive split across any number of
// TCP reads, or many events may arrive in one read. It follows the WHATWG
// event-stream rules for fields, CRLF/LF/CR line endings and multi-line data.
package sse

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net/http"
	"strconv"
)

// MaxLineBytes bounds one line (one data field) to stop a broken upstream
// from growing memory without limit.
const MaxLineBytes = 16 << 20

// ErrLineTooLong is returned when a single line exceeds MaxLineBytes.
var ErrLineTooLong = errors.New("sse: line too long")

// Event is one dispatched event, or a standalone comment.
type Event struct {
	Event   string
	ID      string
	Data    []byte // data lines joined with "\n"
	Comment []byte // set (and nothing else) for a comment line such as a keep-alive
	HasData bool
}

// IsComment reports whether e is a comment rather than an event.
func (e *Event) IsComment() bool { return e.Comment != nil }

// Reader parses an event stream.
type Reader struct {
	r       *bufio.Reader
	line    []byte
	pending bool // saw a field for the current event
	ev      Event
	out     Event
	data    bytes.Buffer
}

// NewReader returns a Reader on r.
func NewReader(r io.Reader) *Reader {
	return &Reader{r: bufio.NewReaderSize(r, 32<<10)}
}

// Next returns the next event or comment. Comments are returned only between
// events, so a keep-alive can be forwarded without splitting an event. At the
// end of the stream an unterminated final event is still returned; after that
// Next returns io.EOF.
//
// The returned Event's slices are valid until the next call to Next.
func (r *Reader) Next() (*Event, error) {
	for {
		line, err := r.readLine()
		if err != nil {
			if errors.Is(err, io.EOF) && r.pending {
				return r.dispatch(), nil
			}
			return nil, err
		}
		if len(line) == 0 {
			if r.pending {
				return r.dispatch(), nil
			}
			continue
		}
		if line[0] == ':' {
			if !r.pending {
				r.out = Event{Comment: bytes.TrimPrefix(line[1:], []byte(" "))}
				if r.out.Comment == nil {
					r.out.Comment = []byte{}
				}
				return &r.out, nil
			}
			continue
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "data":
			if r.ev.HasData {
				r.data.WriteByte('\n')
			}
			r.data.Write(value)
			r.ev.HasData = true
			r.pending = true
		case "event":
			r.ev.Event = string(value)
			r.pending = true
		case "id":
			if !bytes.ContainsRune(value, 0) {
				r.ev.ID = string(value)
			}
			r.pending = true
		case "retry":
			if _, err := strconv.Atoi(string(value)); err == nil {
				r.pending = true
			}
		default:
			// Unknown fields are ignored, per spec.
		}
	}
}

func (r *Reader) dispatch() *Event {
	r.ev.Data = r.data.Bytes()
	ev := r.ev
	r.ev = Event{}
	r.data.Reset() // ev.Data stays valid until the next write to r.data
	r.pending = false
	r.out = ev
	return &r.out
}

// readLine returns one line without its terminator. It accepts "\n", "\r\n"
// and a lone "\r".
func (r *Reader) readLine() ([]byte, error) {
	r.line = r.line[:0]
	for {
		b, err := r.r.ReadByte()
		if err != nil {
			if errors.Is(err, io.EOF) && len(r.line) > 0 {
				return r.line, nil
			}
			return nil, err
		}
		switch b {
		case '\n':
			return r.line, nil
		case '\r':
			if nb, err := r.r.Peek(1); err == nil && nb[0] == '\n' {
				_, _ = r.r.ReadByte()
			}
			return r.line, nil
		}
		if len(r.line) >= MaxLineBytes {
			return nil, ErrLineTooLong
		}
		r.line = append(r.line, b)
	}
}

// Writer writes events to an http.ResponseWriter and flushes after each.
type Writer struct {
	w  io.Writer
	rc *http.ResponseController
}

// NewWriter returns a Writer for w.
func NewWriter(w http.ResponseWriter) *Writer {
	return &Writer{w: w, rc: http.NewResponseController(w)}
}

// Data writes one "data:" event. Multi-line data is split into several data
// fields so the client reassembles exactly the same bytes.
func (w *Writer) Data(data []byte) error {
	buf := make([]byte, 0, len(data)+16)
	for {
		i := bytes.IndexByte(data, '\n')
		buf = append(buf, "data: "...)
		if i < 0 {
			buf = append(buf, data...)
			buf = append(buf, '\n')
			break
		}
		buf = append(buf, data[:i]...)
		buf = append(buf, '\n')
		data = data[i+1:]
	}
	buf = append(buf, '\n')
	return w.write(buf)
}

// Event writes a full event, including an event name and id when set.
func (w *Writer) Event(e *Event) error {
	if e.IsComment() {
		return w.Comment(e.Comment)
	}
	var buf []byte
	if e.Event != "" {
		buf = append(buf, "event: "...)
		buf = append(buf, e.Event...)
		buf = append(buf, '\n')
	}
	if e.ID != "" {
		buf = append(buf, "id: "...)
		buf = append(buf, e.ID...)
		buf = append(buf, '\n')
	}
	if len(buf) > 0 {
		if _, err := w.w.Write(buf); err != nil {
			return err
		}
	}
	return w.Data(e.Data)
}

// Comment writes a comment line (used for keep-alives).
func (w *Writer) Comment(c []byte) error {
	buf := make([]byte, 0, len(c)+4)
	buf = append(buf, ": "...)
	buf = append(buf, bytes.ReplaceAll(c, []byte("\n"), nil)...)
	buf = append(buf, '\n', '\n')
	return w.write(buf)
}

func (w *Writer) write(b []byte) error {
	if _, err := w.w.Write(b); err != nil {
		return err
	}
	return w.rc.Flush()
}
