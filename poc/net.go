package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"time"
)

// wire is one line of the protocol: JSON, newline-terminated.
// POC: plain TCP, no encryption, no authentication.
type wire struct {
	T    string `json:"t"` // hello | msg | ack | typing
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
	Text string `json:"text,omitempty"`
}

// Events delivered to the UI.
type (
	peerUpMsg    struct{ addr string }
	peerHelloMsg struct{ name string }
	peerDownMsg  struct{}
	incomingMsg  struct{ id, text string }
	ackMsg       struct{ id string }
	typingMsg    struct{}
	statusMsg    struct{ text string }
)

var errNoPeer = errors.New("sin conexión")

// Link owns the single peer connection.
type Link struct {
	name string
	emit func(any)

	mu   sync.Mutex
	conn net.Conn
}

func NewLink(name string, emit func(any)) *Link {
	return &Link{name: name, emit: emit}
}

func (l *Link) Send(w wire) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn == nil {
		return errNoPeer
	}
	b, err := json.Marshal(w)
	if err != nil {
		return err
	}
	_, err = l.conn.Write(append(b, '\n'))
	return err
}

func (l *Link) setConn(c net.Conn) {
	l.mu.Lock()
	l.conn = c
	l.mu.Unlock()
}

// Listen waits for a peer, serves it until it drops, then waits again.
func (l *Link) Listen(ctx context.Context, addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	go func() { <-ctx.Done(); ln.Close() }()
	go func() {
		for {
			l.emit(statusMsg{"esperando conexión en " + ln.Addr().String()})
			c, err := ln.Accept()
			if err != nil {
				return
			}
			l.serve(ctx, c)
		}
	}()
	return nil
}

// Dial connects to a peer and reconnects whenever the link drops.
func (l *Link) Dial(ctx context.Context, addr string) {
	go func() {
		var d net.Dialer
		for ctx.Err() == nil {
			l.emit(statusMsg{"conectando a " + addr + "…"})
			c, err := d.DialContext(ctx, "tcp", addr)
			if err != nil {
				select {
				case <-ctx.Done():
					return
				case <-time.After(2 * time.Second):
				}
				continue
			}
			l.serve(ctx, c)
		}
	}()
}

func (l *Link) serve(ctx context.Context, c net.Conn) {
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()

	l.setConn(c)
	l.emit(peerUpMsg{c.RemoteAddr().String()})
	_ = l.Send(wire{T: "hello", Name: l.name})

	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		var w wire
		if json.Unmarshal(sc.Bytes(), &w) != nil {
			continue
		}
		switch w.T {
		case "hello":
			l.emit(peerHelloMsg{w.Name})
		case "msg":
			l.emit(incomingMsg{w.ID, w.Text})
			_ = l.Send(wire{T: "ack", ID: w.ID})
		case "ack":
			l.emit(ackMsg{w.ID})
		case "typing":
			l.emit(typingMsg{})
		}
	}

	l.setConn(nil)
	c.Close()
	l.emit(peerDownMsg{})
}
