package transport

import (
	"bufio"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/isaiah76/irc-over-ssh/internal/protocol"
)

const readerBufSize = 1024

// Conn wraps a net.Conn with line-framed IRC message reading and writing.
// ReadMessage and WriteMessage are safe to call concurrently from one reader
// goroutine and one writer goroutine respectively.
type Conn struct {
	raw              net.Conn
	r                *bufio.Reader
	w                *bufio.Writer
	readDeadlineSet  bool
	writeDeadlineSet bool
	writeMu          sync.Mutex
	closeOnce        sync.Once
	closeErr         error
}

// NewConn wraps an existing net.Conn as a framed IRC connection.
func NewConn(nc net.Conn) *Conn {
	return &Conn{
		raw: nc,
		r:   bufio.NewReaderSize(nc, readerBufSize),
		w:   bufio.NewWriterSize(nc, readerBufSize),
	}
}

// ReadMessage reads a single CRLF/LF-terminated IRC message.
// A non-zero deadline applies a read timeout for the operation.
func (c *Conn) ReadMessage(deadline time.Time) (protocol.Message, error) {
	if !deadline.IsZero() || c.readDeadlineSet {
		if err := c.raw.SetReadDeadline(deadline); err != nil {
			return protocol.Message{}, err
		}
		c.readDeadlineSet = !deadline.IsZero()
	}

	line, err := c.r.ReadSlice('\n')
	if err != nil {
		if errors.Is(err, bufio.ErrBufferFull) {
			return protocol.Message{}, protocol.ErrLineTooLong
		}
		if err == io.EOF && len(line) > 0 {
			return protocol.ParseMessage(string(line))
		}
		return protocol.Message{}, err
	}

	return protocol.ParseMessage(string(line))
}

// WriteMessage serializes and flushes a single IRC message.
// A non-zero deadline applies a write timeout for the operation.
func (c *Conn) WriteMessage(msg protocol.Message, deadline time.Time) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	if !deadline.IsZero() || c.writeDeadlineSet {
		if err := c.raw.SetWriteDeadline(deadline); err != nil {
			return err
		}
		c.writeDeadlineSet = !deadline.IsZero()
	}
	if _, err := c.w.Write(msg.Bytes()); err != nil {
		return err
	}
	return c.w.Flush()
}

// RemoteAddr returns the remote network address of the underlying connection.
func (c *Conn) RemoteAddr() net.Addr {
	return c.raw.RemoteAddr()
}

// LocalAddr returns the local network address of the underlying connection.
func (c *Conn) LocalAddr() net.Addr {
	return c.raw.LocalAddr()
}

// Close closes the underlying connection idempotently.
func (c *Conn) Close() error {
	c.closeOnce.Do(func() {
		c.closeErr = c.raw.Close()
	})
	return c.closeErr
}
