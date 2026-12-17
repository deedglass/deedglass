package main

import (
	"net"
	"sync"
)

// limitedListener caps the number of connections handed to the HTTP server.
// A client above the cap waits for a slot held by an open connection instead of
// being accepted and then failing when the process runs out of file descriptors.
type limitedListener struct {
	net.Listener
	slots chan struct{}
	done  chan struct{}
	once  sync.Once
}

func newLimitedListener(ln net.Listener, max int) net.Listener {
	if max < 1 {
		max = 1
	}
	return &limitedListener{
		Listener: ln,
		slots:    make(chan struct{}, max),
		done:     make(chan struct{}),
	}
}

func (l *limitedListener) Accept() (net.Conn, error) {
	select {
	case l.slots <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	conn, err := l.Listener.Accept()
	if err != nil {
		<-l.slots
		return nil, err
	}
	return &limitedConn{Conn: conn, release: func() { <-l.slots }}, nil
}

func (l *limitedListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return l.Listener.Close()
}

// limitedConn releases its slot once, on the first Close.
type limitedConn struct {
	net.Conn
	release func()
	once    sync.Once
}

func (c *limitedConn) Close() error {
	c.once.Do(c.release)
	return c.Conn.Close()
}
