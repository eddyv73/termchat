package ui

import (
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/eddyv73/termchat/internal/proto"
)

// The bell rings for someone else's message unless the user is looking at
// that chat, sound is muted, or it rang a moment ago.
func TestBell(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	id := int64(100)
	// rang delivers a message from ana (user 2) to conv and reports whether
	// a bell was requested; the throttle is cleared before each call.
	rang := func(conv, from int64) bool {
		t.Helper()
		hs.m.bellAt = time.Time{}
		id++
		hs.ev(proto.EvMessage, "", proto.Message{ID: id, Conv: conv, From: from, FromName: "x", Text: "hola", At: at(15, 0)})
		return !hs.m.bellAt.IsZero()
	}

	if hs.m.current != 1 {
		t.Fatalf("se esperaba general abierto, no %d", hs.m.current)
	}
	if rang(1, 2) {
		t.Error("no debe sonar en el chat abierto con la ventana enfocada")
	}
	if !rang(4, 2) {
		t.Error("debe sonar en otro chat")
	}
	if rang(4, 1) {
		t.Error("no debe sonar con un mensaje propio")
	}

	hs.m.update(tea.BlurMsg{})
	if !rang(1, 2) {
		t.Error("debe sonar en el chat abierto si la ventana no está enfocada")
	}
	hs.m.update(tea.FocusMsg{})
	if rang(1, 2) {
		t.Error("no debe sonar al recuperar el foco")
	}

	// Throttle: a second message right after a bell stays silent.
	if !rang(4, 2) {
		t.Fatal("debe sonar")
	}
	first := hs.m.bellAt
	id++
	hs.ev(proto.EvMessage, "", proto.Message{ID: id, Conv: 4, From: 2, FromName: "x", Text: "otra", At: at(15, 1)})
	if !hs.m.bellAt.Equal(first) || hs.m.bellPending {
		t.Error("dos mensajes seguidos deben sonar una sola vez")
	}

	hs.key("f2")
	if !hs.m.muted || rang(4, 2) {
		t.Error("f2 debe apagar el sonido")
	}
	hs.key("f2")
	if hs.m.muted || !rang(4, 2) {
		t.Error("f2 debe volver a encenderlo")
	}

	if hs.m.unreadTotal() == 0 {
		t.Error("los no leídos deben contarse para el título")
	}
}
