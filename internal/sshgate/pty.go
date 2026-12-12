package sshgate

import (
	"encoding/binary"
	"io"
	"sync"

	"golang.org/x/crypto/ssh"
)

const (
	defaultCols = 80
	defaultRows = 24
)

func parsePTYRequest(payload []byte) (term string, cols, rows int, ok bool) {
	if len(payload) < 4 {
		return "", 0, 0, false
	}
	termLen := int(binary.BigEndian.Uint32(payload[:4]))
	if termLen < 0 || len(payload) < 4+termLen+16 {
		return "", 0, 0, false
	}
	term = string(payload[4 : 4+termLen])
	rest := payload[4+termLen:]
	cols = int(binary.BigEndian.Uint32(rest[0:4]))
	rows = int(binary.BigEndian.Uint32(rest[4:8]))
	if cols <= 0 {
		cols = defaultCols
	}
	if rows <= 0 {
		rows = defaultRows
	}
	return term, cols, rows, true
}

func parseWindowChange(payload []byte) (cols, rows int, ok bool) {
	if len(payload) < 8 {
		return 0, 0, false
	}
	cols = int(binary.BigEndian.Uint32(payload[0:4]))
	rows = int(binary.BigEndian.Uint32(payload[4:8]))
	if cols <= 0 || rows <= 0 {
		return 0, 0, false
	}
	return cols, rows, true
}

func sendExitStatus(ch ssh.Channel, code uint32) {
	var payload [4]byte
	binary.BigEndian.PutUint32(payload[:], code)
	_, _ = ch.SendRequest("exit-status", false, payload[:])
}

// crlfWriter translates bare LF bytes into CRLF for raw SSH PTY channels.
type crlfWriter struct {
	mu     sync.Mutex
	w      io.Writer
	prevCR bool
}

func newCRLFWriter(w io.Writer) *crlfWriter {
	return &crlfWriter{w: w}
}

func (cw *crlfWriter) Write(p []byte) (int, error) {
	cw.mu.Lock()
	defer cw.mu.Unlock()

	out := make([]byte, 0, len(p)+16)
	for _, b := range p {
		if b == '\n' && !cw.prevCR {
			out = append(out, '\r', '\n')
		} else {
			out = append(out, b)
		}
		cw.prevCR = b == '\r'
	}

	written := 0
	for written < len(out) {
		n, err := cw.w.Write(out[written:])
		written += n
		if err != nil {
			return len(p), err
		}
	}
	return len(p), nil
}
