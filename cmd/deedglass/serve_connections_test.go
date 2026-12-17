package main

import (
	"net"
	"testing"
	"time"
)

func TestLimitedListenerWaitsAtCap(t *testing.T) {
	base, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := newLimitedListener(base, 2)
	accepted := make(chan net.Conn, 32)
	stopped := make(chan error, 1)
	var got []net.Conn
	t.Cleanup(func() {
		ln.Close()
		for _, c := range got {
			c.Close()
		}
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				stopped <- err
				return
			}
			accepted <- c
		}
	}()

	take := func(n int, within time.Duration) {
		t.Helper()
		deadline := time.After(within)
		for i := 0; i < n; i++ {
			select {
			case c := <-accepted:
				got = append(got, c)
			case <-deadline:
				t.Fatalf("accepted %d of %d connections", i, n)
			}
		}
	}
	dial := func(n int) []net.Conn {
		t.Helper()
		cs := make([]net.Conn, 0, n)
		for i := 0; i < n; i++ {
			c, err := net.Dial("tcp", base.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			cs = append(cs, c)
		}
		return cs
	}

	first := dial(2)
	extra := dial(5)
	t.Cleanup(func() {
		for _, c := range append(first, extra...) {
			c.Close()
		}
	})
	take(2, 2*time.Second)

	select {
	case c := <-accepted:
		got = append(got, c)
		t.Fatal("accepted a connection while the cap was full")
	case <-time.After(150 * time.Millisecond):
	}

	// Free the slot from the server side of one connection, not the client side.
	got[0].Close()
	for i := 0; i < 5; i++ {
		take(1, 2*time.Second)
		got[len(got)-1].Close()
	}

	ln.Close()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("accept loop did not stop after Close")
	}
}
