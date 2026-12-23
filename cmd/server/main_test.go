package main

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"testing/synctest"
	"time"
)

// pipeListener hands the server one in-memory connection, so the test can run on synctest's fake clock.
type pipeListener struct {
	conns chan net.Conn
}

func (l pipeListener) Accept() (net.Conn, error) {
	c, ok := <-l.conns
	if !ok {
		return nil, net.ErrClosed
	}
	return c, nil
}
func (l pipeListener) Close() error   { return nil }
func (l pipeListener) Addr() net.Addr { return &net.TCPAddr{} }

func connect(t *testing.T) net.Conn {
	client, server := net.Pipe()
	l := pipeListener{make(chan net.Conn, 1)}
	l.conns <- server
	srv := newServer("", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			w.WriteHeader(http.StatusRequestTimeout)
		}
	}))
	go srv.Serve(l)
	t.Cleanup(func() {
		client.Close()
		close(l.conns)
		srv.Close()
		time.Sleep(time.Second) // the server lingers briefly after closing a connection
	})
	return client
}

func send(t *testing.T, conn net.Conn, request string) int {
	t.Helper()
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode
}

func TestQuietConnectionsStayUsable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn := connect(t)
		for range 3 { // the first wait is before the connection has carried any request
			time.Sleep(time.Hour)
			if got := send(t, conn, "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 2\r\n\r\n{}"); got != http.StatusOK {
				t.Fatalf("status %d", got)
			}
		}
	})
}

func TestStalledBodyIsCutOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		got := send(t, connect(t), "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 2\r\n\r\n{")
		if waited := time.Since(start); got != http.StatusRequestTimeout || waited != 15*time.Second {
			t.Fatalf("status %d after %v", got, waited)
		}
	})
}

func TestDatabaseCertificateIsChecked(t *testing.T) {
	for url, checked := range map[string]bool{
		"postgres://u:p@db.example.com/stor?sslmode=require":                         true,
		"postgres://u:p@db.example.com/stor?sslmode=require&channel_binding=require": true,
		"postgres://u:p@db.example.com/stor?sslmode=verify-full":                     true,
		"postgres://u:p@localhost/stor?sslmode=disable":                              false,
	} {
		pool, err := openPool(context.Background(), url)
		if err != nil {
			t.Fatal(err)
		}
		tls := pool.Config().ConnConfig.TLSConfig
		if got := tls != nil && !tls.InsecureSkipVerify && tls.ServerName == "db.example.com"; got != checked {
			t.Errorf("%s: checked = %v", url, got)
		}
		pool.Close()
	}
}
