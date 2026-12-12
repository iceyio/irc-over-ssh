package tunnel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
)

// Forwarder listens on a local TCP address and forwards each connection over an SSH tunnel.
type Forwarder struct {
	sess       *sshSession
	ln         net.Listener
	remoteAddr string

	stopOnce sync.Once
	stopCh   chan struct{}
	wg       sync.WaitGroup
}

// StartForwarder establishes an SSH session and starts forwarding connections from localAddr to remoteAddr.
func StartForwarder(ctx context.Context, cfg Config, localAddr, remoteAddr string) (*Forwarder, error) {
	sess, err := dialSSH(ctx, cfg)
	if err != nil {
		return nil, err
	}

	ln, err := net.Listen("tcp", localAddr)
	if err != nil {
		sess.closeAll()
		return nil, fmt.Errorf("forwarder listen %s: %w", localAddr, err)
	}

	f := &Forwarder{
		sess:       sess,
		ln:         ln,
		remoteAddr: remoteAddr,
		stopCh:     make(chan struct{}),
	}

	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		f.acceptLoop(ctx)
	}()

	go func() {
		select {
		case <-ctx.Done():
			_ = f.Close()
		case <-f.stopCh:
		}
	}()

	return f, nil
}

// Addr returns the local TCP address the forwarder is listening on.
func (f *Forwarder) Addr() net.Addr {
	return f.ln.Addr()
}

// Close stops the forwarder listener, closes the SSH session, and waits for active streams.
func (f *Forwarder) Close() error {
	var err error
	f.stopOnce.Do(func() {
		close(f.stopCh)
		err = f.ln.Close()
		f.sess.closeAll()
	})
	f.wg.Wait()
	return err
}

func (f *Forwarder) acceptLoop(ctx context.Context) {
	for {
		localConn, err := f.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			select {
			case <-f.stopCh:
				return
			default:
				continue
			}
		}

		f.wg.Add(1)
		go func(lc net.Conn) {
			defer f.wg.Done()
			f.handleConn(ctx, lc)
		}(localConn)
	}
}

func (f *Forwarder) handleConn(ctx context.Context, localConn net.Conn) {
	defer localConn.Close()

	remoteConn, err := f.sess.client.DialContext(ctx, "tcp", f.remoteAddr)
	if err != nil {
		return
	}
	defer remoteConn.Close()

	var copyWG sync.WaitGroup
	copyWG.Add(2)

	go func() {
		defer copyWG.Done()
		_, _ = io.Copy(remoteConn, localConn)
		if cw, ok := remoteConn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()

	go func() {
		defer copyWG.Done()
		_, _ = io.Copy(localConn, remoteConn)
		if cw, ok := localConn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()

	copyWG.Wait()
}
