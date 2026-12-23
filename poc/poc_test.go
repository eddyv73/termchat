package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

// Two links over loopback: message goes one way, ack comes back.
func TestLinkRoundTrip(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	a, b := make(chan any, 32), make(chan any, 32)
	la := NewLink("eddy", func(m any) { a <- m })
	lb := NewLink("ana", func(m any) { b <- m })

	if err := la.Listen(ctx, "127.0.0.1:47771"); err != nil {
		t.Fatal(err)
	}
	lb.Dial(ctx, "127.0.0.1:47771")

	wait := func(ch chan any, want string) any {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			select {
			case m := <-ch:
				if fmt.Sprintf("%T", m) == want {
					return m
				}
			case <-deadline:
				t.Fatalf("timeout esperando %s", want)
			}
		}
	}

	if h := wait(a, "main.peerHelloMsg").(peerHelloMsg); h.name != "ana" {
		t.Fatalf("hello = %q", h.name)
	}
	wait(b, "main.peerHelloMsg")

	if err := lb.Send(wire{T: "msg", ID: "1", Text: "hola"}); err != nil {
		t.Fatal(err)
	}
	if in := wait(a, "main.incomingMsg").(incomingMsg); in.text != "hola" {
		t.Fatalf("texto = %q", in.text)
	}
	if ack := wait(b, "main.ackMsg").(ackMsg); ack.id != "1" {
		t.Fatalf("ack = %q", ack.id)
	}
}

// Renders a sample conversation so the layout can be eyeballed with -v.
func TestRenderSample(t *testing.T) {
	var m tea.Model = newModel("eddy", NewLink("eddy", func(any) {}))
	at := time.Date(2026, 12, 23, 14, 2, 0, 0, time.Local)
	for _, msg := range []tea.Msg{
		tea.WindowSizeMsg{Width: 72, Height: 22},
		peerUpMsg{"192.168.1.20:52114"},
		peerHelloMsg{"ana"},
		incomingMsg{"a1", "hola! ya quedó la conexión?"},
	} {
		m, _ = m.Update(msg)
	}
	mm := m.(model)
	mm.add(chatMsg{kind: mine, id: "e1", text: "sí, directo de IP a IP. Este es un mensaje más largo para ver cómo se parte en varias líneas dentro de la burbuja.", at: at, acked: true})
	mm.add(chatMsg{kind: mine, id: "e2", text: "se ve bien?", at: at})
	mm.peerTyping = time.Now()
	out := mm.View().Content
	if out == "" {
		t.Fatal("vista vacía")
	}
	t.Log("\n" + out)
}
