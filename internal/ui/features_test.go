package ui

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"golang.org/x/image/bmp"

	"github.com/eddyv73/termchat/internal/proto"
)

// selIndex is the index of message id in the open chat (-1: not loaded).
func (hs *harness) index(id int64) int {
	for i, msg := range hs.m.cur().msgs {
		if msg.ID == id {
			return i
		}
	}
	return -1
}

// sgr is the escape sequence that opens a style.
func sgr(st lipgloss.Style) string { return strings.SplitN(st.Render("X"), "X", 2)[0] }

// rows returns the lines of the screen that contain s.
func rows(scr, s string) []string {
	var out []string
	for _, l := range strings.Split(scr, "\n") {
		if strings.Contains(l, s) {
			out = append(out, l)
		}
	}
	return out
}

// ---- 1. Reply / quote ----

func TestReplyBarSendAndCancel(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	hs.history(1, false, sampleMessages()...)

	// By mouse: right click, "Responder".
	r := hs.region(rgMsg, 0, 0)
	hs.rightClick(r.x+3, r.y)
	if got := hs.menuLabels(); got[0] != "Responder" || contains(got, "Editar") {
		t.Fatalf("menú de un mensaje ajeno: %v", got)
	}
	hs.clickMenu("Responder")
	if hs.m.replyTo == nil || hs.m.replyTo.ID != 10 || hs.m.focus != focusInput {
		t.Fatalf("Responder debía dejar la respuesta lista y el foco en la escritura: %+v", hs.m.replyTo)
	}
	scr := hs.want("▎ Respondiendo a ana · ya quedó el servidor?", "[x]", "esc cancelar")
	t.Log("\n" + scr)
	checkFrame(t, hs.m, "respondiendo")
	g := hs.m.geom()
	if g.barH != 1 || g.barY != g.inY-1 || g.msgY+g.msgH+2 != g.barY {
		t.Fatalf("la barra va justo encima de la escritura: %+v", g)
	}
	hs.typeText("claro")
	hs.key("enter")
	if !hs.fb.has("send 1 claro reply=10") || hs.m.replyTo != nil || hs.m.geom().barH != 0 {
		t.Fatalf("la respuesta debía enviarse con reply_to y cerrar la barra: %v", hs.fb.calls)
	}
	hs.wantNot("Respondiendo a")
	// The next message is a normal one again.
	hs.typeText("otra")
	hs.key("enter")
	if !hs.fb.has("send 1 otra") {
		t.Fatalf("el siguiente mensaje no lleva cita: %v", hs.fb.calls)
	}

	// By keyboard: up to the messages, r. Esc cancels and keeps the text.
	hs.key("up", "end")
	if hs.m.focus != focusMessages || hs.m.cur().sel != 2 {
		t.Fatalf("↑ con la escritura vacía va a los mensajes: focus=%d sel=%d", hs.m.focus, hs.m.cur().sel)
	}
	hs.key("up", "r")
	if hs.m.replyTo == nil || hs.m.replyTo.ID != 11 || hs.m.focus != focusInput {
		t.Fatalf("r debía responder al mensaje elegido: %+v", hs.m.replyTo)
	}
	hs.want("Respondiendo a ti · sí, corriendo en local")
	hs.typeText("mmm")
	hs.key("esc")
	if hs.m.replyTo != nil || hs.m.input.Value() != "mmm" {
		t.Fatalf("Esc cancela la respuesta, no lo escrito: %+v %q", hs.m.replyTo, hs.m.input.Value())
	}
	hs.key("enter")
	if hs.fb.last("send") != "send 1 mmm" {
		t.Fatalf("tras cancelar se envía sin cita: %q", hs.fb.last("send"))
	}

	// [x] cancels with the mouse; changing chat cancels too.
	hs.key("up", "end", "r")
	hs.clickRegion(rgComposeCancel, 0, 0)
	if hs.m.replyTo != nil {
		t.Fatal("[x] debía cancelar la respuesta")
	}
	hs.key("up", "end", "r")
	hs.clickRegion(rgSideConv, 2, 0)
	if hs.m.replyTo != nil || hs.m.current != 2 {
		t.Fatal("al cambiar de chat la respuesta pendiente se descarta")
	}
	hs.clickRegion(rgSideConv, 1, 0)

	// A file sent while answering is the answer.
	hs.key("up", "home", "r")
	path := filepath.Join(t.TempDir(), "foto.png")
	os.WriteFile(path, []byte("x"), 0o644)
	hs.key("ctrl+o")
	hs.run(hs.send(tea.PasteMsg{Content: path}))
	hs.key("enter")
	if !hs.fb.has("upload 1 reply=10") || hs.m.replyTo != nil {
		t.Fatalf("el archivo debía subir con reply_to: %v (reply %+v)", hs.fb.calls, hs.m.replyTo)
	}

	// The original disappears while answering: the answer is dropped.
	hs.key("up", "home", "r")
	hs.ev(proto.EvDeleted, "", proto.DeletedData{Conv: 1, Msg: 10})
	if hs.m.replyTo != nil {
		t.Fatal("si borran el original la respuesta pendiente se cancela")
	}
}

func quoted() []proto.Message {
	return append(sampleMessages(),
		proto.Message{ID: 13, Conv: 1, From: 1, FromName: "eddy", Text: "claro", At: at(14, 4),
			Reply: &proto.Reply{ID: 10, From: 2, FromName: "ana", Text: "ya quedó\nel servidor?"}},
		proto.Message{ID: 14, Conv: 1, From: 2, FromName: "ana", Text: "ok", At: at(14, 4),
			Reply: &proto.Reply{ID: 3, Gone: true}},
		proto.Message{ID: 15, Conv: 1, From: 3, FromName: "luis", Text: "mira", At: at(14, 4),
			Reply: &proto.Reply{ID: 12, From: 3, FromName: "luis", Text: "notas.pdf", File: true}},
		proto.Message{ID: 16, Conv: 1, From: 2, FromName: "ana", Text: "eso", At: at(14, 4),
			Reply: &proto.Reply{ID: 11, From: 1, FromName: "eddy", Text: "sí, corriendo en local"}},
	)
}

func TestQuoteRenderingAndJump(t *testing.T) {
	hs := newMain(t, 80, 40, false)
	hs.history(1, false, quoted()...)
	scr := hs.want("▎ ana", "▎ ya quedó el servidor?", "▎ mensaje eliminado", "▎ luis", "▎ ▤ notas.pdf", "▎ Tú", "▎ sí, corriendo en local")
	t.Log("\n" + scr)
	checkFrame(t, hs.m, "citas")
	// The quote sits inside the bubble, above the text.
	lines := strings.Split(scr, "\n")
	for i, l := range lines {
		if strings.Contains(l, "▎ ya quedó el servidor?") {
			if !strings.Contains(lines[i-1], "▎ ana") || !strings.Contains(lines[i+1], "claro") {
				t.Fatalf("la cita va entre el autor y el texto:\n%s", strings.Join(lines[i-1:i+2], "\n"))
			}
		}
	}
	// The author of the quote keeps their colour; the bar is drawn with it.
	raw := strings.Join(hs.m.render(), "\n")
	if want := stTheirs.Foreground(nameColor(3)).Render("▎ "); !strings.Contains(raw, want) {
		t.Error("la barra de la cita debía llevar el color de su autor")
	}

	// Click on the quote: jump to the original, which is loaded.
	q := hs.region(rgQuote, 0, hs.index(16))
	hs.click(q.x+2, q.y)
	c := hs.m.cur()
	if c.sel != hs.index(11) || hs.m.focus != focusMessages || !hs.m.flashing(1, 11) {
		t.Fatalf("el clic en la cita debía ir al original: sel=%d focus=%d", c.sel, hs.m.focus)
	}
	if !strings.Contains(strings.Join(hs.m.render(), "\n"), sgr(stFlash)+"sí, corriendo en local") {
		t.Error("el mensaje alcanzado debía verse resaltado")
	}
	hs.now = hs.now.Add(flashShown + time.Second)
	if hs.m.flashing(1, 11) || strings.Contains(strings.Join(hs.m.render(), "\n"), sgr(stFlash)+"sí, corriendo en local") {
		t.Error("el resaltado debía apagarse solo")
	}

	// Keyboard: o on the selected answer; the menu offers it as well.
	c.sel = hs.index(13)
	hs.key("o")
	if c.sel != hs.index(10) || !hs.m.flashing(1, 10) {
		t.Fatalf("o debía ir al original: sel=%d", c.sel)
	}
	hs.key("o")
	hs.want("Ese mensaje no responde a otro.")
	c.sel = hs.index(13)
	hs.key("ctrl+x")
	if !contains(hs.menuLabels(), "Ir al mensaje original") || !contains(hs.menuLabels(), "Editar") {
		t.Fatalf("menú de una respuesta propia: %v", hs.menuLabels())
	}
	hs.key("esc")
	// A deleted original: nowhere to go, and the menu does not offer it.
	c.sel = hs.index(14)
	hs.key("o")
	hs.want("El mensaje original fue eliminado.")
	hs.key("ctrl+x")
	if contains(hs.menuLabels(), "Ir al mensaje original") {
		t.Fatalf("sin original no se ofrece ir a él: %v", hs.menuLabels())
	}
	hs.key("esc")

	// Deleting and editing the original updates the quotes already on screen.
	hs.ev(proto.EvEdited, "", proto.Message{ID: 11, Conv: 1, From: 1, FromName: "eddy", Text: "sí, en producción", At: at(14, 2), Edited: at(14, 9)})
	hs.want("▎ sí, en producción")
	hs.ev(proto.EvDeleted, "", proto.DeletedData{Conv: 1, Msg: 10})
	if n := strings.Count(hs.screen(), "▎ mensaje eliminado"); n != 2 {
		t.Fatalf("la cita de un mensaje borrado dice que fue eliminado (%d)\n%s", n, hs.screen())
	}
}

func TestJumpPagesHistoryWithBound(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	msgs := manyMessages(30, 100)
	msgs = append(msgs, proto.Message{ID: 200, Conv: 1, From: 2, FromName: "ana", Text: "respuesta", At: at(14, 4),
		Reply: &proto.Reply{ID: 40, From: 3, FromName: "luis", Text: "el original"}})
	hs.history(1, true, msgs...)
	hs.fb.calls = nil
	hs.clickRegion(rgQuote, 0, 30)
	if got := hs.fb.last("history"); got != "history 1 before=100 limit=200" {
		t.Fatalf("el salto debía pedir la página anterior: %q", got)
	}
	// A page that still does not have it: the next one is asked for.
	hs.history(1, true, manyMessages(20, 60)...)
	if got := hs.fb.last("history"); got != "history 1 before=60 limit=200" {
		t.Fatalf("debía seguir hacia atrás: %q", got)
	}
	hs.history(1, true, manyMessages(30, 30)...)
	c := hs.m.cur()
	if hs.m.jump != nil || c.sel < 0 || c.msgs[c.sel].ID != 40 || hs.m.focus != focusMessages || !hs.m.flashing(1, 40) {
		t.Fatalf("al llegar la página el mensaje queda elegido: sel=%d jump=%+v", c.sel, hs.m.jump)
	}
	if !strings.Contains(hs.screen(), "mensaje número 40") {
		t.Fatalf("el mensaje alcanzado debía quedar a la vista\n%s", hs.screen())
	}

	// Bounded: after jumpPages pages without finding it, it says so.
	hs = newMain(t, 80, 24, false)
	first := int64(100000)
	hs.history(1, true, append(manyMessages(5, first),
		proto.Message{ID: first + 50, Conv: 1, From: 2, FromName: "ana", Text: "respuesta", At: at(14, 4),
			Reply: &proto.Reply{ID: 7, From: 3, FromName: "luis", Text: "muy viejo"}})...)
	hs.fb.calls = nil
	hs.clickRegion(rgQuote, 0, 5)
	for i := 0; i < jumpPages+3 && hs.m.jump != nil; i++ {
		first -= 5
		hs.history(1, true, manyMessages(5, first)...)
	}
	asked := 0
	for _, call := range hs.fb.calls {
		if strings.HasPrefix(call, "history 1 ") {
			asked++
		}
	}
	if hs.m.jump != nil || asked != jumpPages {
		t.Fatalf("el salto debía rendirse tras %d páginas: pidió %d", jumpPages, asked)
	}
	hs.want("No se llegó al mensaje: es demasiado antiguo")

	// The history ends without it (it was deleted): said too, not silent.
	hs = newMain(t, 80, 24, false)
	hs.history(1, true, append(manyMessages(5, 100),
		proto.Message{ID: 150, Conv: 1, From: 2, FromName: "ana", Text: "respuesta", At: at(14, 4),
			Reply: &proto.Reply{ID: 7, From: 3, FromName: "luis", Text: "ya no está"}})...)
	hs.clickRegion(rgQuote, 0, 5)
	hs.history(1, false, manyMessages(5, 50)...)
	if hs.m.jump != nil {
		t.Fatal("sin más historial el salto termina")
	}
	hs.want("No se llegó al mensaje: ya no existe.")

	// Offline: nothing can be asked, and it is not left pending.
	hs = newMain(t, 80, 24, false)
	hs.history(1, true, append(manyMessages(5, 100),
		proto.Message{ID: 150, Conv: 1, From: 2, FromName: "ana", Text: "respuesta", At: at(14, 4),
			Reply: &proto.Reply{ID: 7, From: 3, FromName: "luis", Text: "lejos"}})...)
	hs.fb.offline = true
	hs.clickRegion(rgQuote, 0, 5)
	if hs.m.jump != nil {
		t.Fatal("sin conexión el salto no queda pendiente")
	}
	hs.want("No se llegó al mensaje: no hay conexión")
}

// ---- 2. Edit ----

func TestEditFlow(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	msgs := append(sampleMessages(), proto.Message{ID: 13, Conv: 1, From: 1, FromName: "eddy", Text: "nos vemos\nmañana", At: at(14, 4)})
	hs.history(1, false, msgs...)

	// The menu offers Editar only on own text messages.
	for idx, want := range map[int]bool{0: false, 1: true, 2: false, 3: true} {
		r := hs.region(rgMsg, 0, idx)
		hs.rightClick(r.x+r.w-4, r.y)
		if contains(hs.menuLabels(), "Editar") != want {
			t.Errorf("mensaje %d: Editar=%v, menú %v", idx, !want, hs.menuLabels())
		}
		hs.key("esc")
	}
	hs.key("esc")

	// ctrl+e edits the last own message, keeping aside what was being typed.
	hs.typeText("borrador")
	hs.key("ctrl+e")
	if hs.m.editing == nil || hs.m.editing.ID != 13 || hs.m.input.Value() != "nos vemos\nmañana" || hs.m.focus != focusInput {
		t.Fatalf("ctrl+e debía cargar el último mensaje propio: %+v %q", hs.m.editing, hs.m.input.Value())
	}
	scr := hs.want("▎ Editando tu mensaje · nos vemos mañana", "[x]", "› nos vemos", "  mañana")
	t.Log("\n" + scr)
	checkFrame(t, hs.m, "editando")
	// Esc cancels and the draft comes back.
	hs.key("esc")
	if hs.m.editing != nil || hs.m.input.Value() != "borrador" || hs.fb.last("edit") != "" {
		t.Fatalf("Esc debía cancelar la edición y devolver el borrador: %q", hs.m.input.Value())
	}

	// Edit and send: CmdEdit with the new text; the draft comes back after.
	hs.key("ctrl+e")
	hs.typeText(" temprano")
	hs.key("enter")
	if got := hs.fb.last("edit"); got != "edit 13 nos vemos\nmañana temprano" {
		t.Fatalf("edición enviada: %q", got)
	}
	if hs.m.editing != nil || hs.m.input.Value() != "borrador" || hs.fb.last("send") != "" {
		t.Fatalf("tras editar vuelve el borrador y no se envía un mensaje nuevo: %q %v", hs.m.input.Value(), hs.fb.calls)
	}
	hs.key("ctrl+u")

	// EvEdited replaces the message and marks it; it is the chat's Last, so
	// the list preview follows.
	hs.ev(proto.EvEdited, hs.fb.lastRef(), proto.Message{ID: 13, Conv: 1, From: 1, FromName: "eddy", Text: "nos vemos\nmañana temprano", At: at(14, 4), Edited: at(14, 6)})
	scr = hs.want("mañana temprano  editado 14:04 ✓", "Tú: nos vemos mañana te…")
	if strings.Contains(scr, "editado 14:02") || hs.m.cur().msgs[3].Edited == 0 {
		t.Fatalf("solo el mensaje editado lleva la marca\n%s", scr)
	}
	// Someone else's edit of an older message: replaced, the preview stays.
	hs.ev(proto.EvEdited, "", proto.Message{ID: 10, Conv: 1, From: 2, FromName: "ana", Text: "ya quedó todo?", At: at(14, 1), Edited: at(14, 7)})
	hs.want("ya quedó todo?  editado 14:01", "Tú: nos vemos mañana te…")
	hs.wantNot("ya quedó el servidor?")
	// In a chat that is not loaded only the preview changes.
	hs.ev(proto.EvEdited, "", proto.Message{ID: 9, Conv: 2, From: 2, FromName: "ana", Text: "listo el despliegue", At: at(13, 0), Edited: at(14, 7)})
	hs.want("ana: listo el despl")

	// Keyboard path on a chosen message: e. Not on other people's, not on files.
	hs.key("up", "end", "e")
	if hs.m.editing == nil || hs.m.editing.ID != 13 {
		t.Fatalf("e debía editar el mensaje elegido: %+v", hs.m.editing)
	}
	// Unchanged text: nothing is sent.
	hs.fb.calls = nil
	hs.key("enter")
	if hs.m.editing != nil || len(hs.fb.calls) != 0 {
		t.Fatalf("sin cambios no se envía nada: %v", hs.fb.calls)
	}
	// Emptied: refused, the edit stays open.
	hs.key("ctrl+e")
	hs.m.setInput("   ")
	hs.key("enter")
	if hs.m.editing == nil || hs.fb.last("edit") != "" {
		t.Fatal("un mensaje no puede quedar vacío")
	}
	hs.want("El mensaje no puede quedar vacío")
	hs.key("esc")
	hs.key("up", "home", "e")
	if hs.m.editing != nil {
		t.Fatal("no se editan mensajes ajenos")
	}
	hs.want("Solo puedes editar tus propios mensajes de texto.")

	// Offline: the correction is not lost.
	hs.key("esc", "ctrl+e")
	hs.typeText("!")
	hs.fb.offline = true
	hs.key("enter")
	if hs.m.editing == nil || !strings.HasSuffix(hs.m.input.Value(), "temprano!") {
		t.Fatalf("sin conexión la edición sigue abierta: %q", hs.m.input.Value())
	}
	// The message is deleted while it is being edited.
	hs.fb.offline = false
	hs.ev(proto.EvDeleted, "", proto.DeletedData{Conv: 1, Msg: 13})
	if hs.m.editing != nil || hs.m.input.Value() != "" {
		t.Fatalf("si borran el mensaje la edición se cancela: %q", hs.m.input.Value())
	}
	// Nothing of one's own left to edit but a file... and ana's.
	hs.ev(proto.EvDeleted, "", proto.DeletedData{Conv: 1, Msg: 11})
	hs.key("ctrl+e")
	hs.want("No hay ningún mensaje tuyo que editar")
}

// ---- 3. Multi-line input ----

func TestMultilineInput(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	hs.history(1, false, sampleMessages()...)
	g0 := hs.m.geom()
	if g0.inH != 1 || g0.barH != 0 || g0.msgH != g0.bodyH-5 {
		t.Fatalf("una línea al empezar: %+v", g0)
	}
	attach0 := hs.region(rgAttachBtn, 0, 0)

	hs.typeText("uno")
	hs.key("alt+enter")
	hs.typeText("dos")
	if hs.m.input.Value() != "uno\ndos" {
		t.Fatalf("alt+enter debía insertar un salto: %q", hs.m.input.Value())
	}
	hs.key("ctrl+j")
	hs.typeText("tres")
	hs.key("shift+enter")
	hs.typeText("cuatro")
	if hs.m.input.Value() != "uno\ndos\ntres\ncuatro" || hs.fb.last("send") != "" {
		t.Fatalf("ctrl+j y shift+enter insertan saltos y no envían: %q", hs.m.input.Value())
	}
	g := hs.m.geom()
	if g.inH != 4 || g.msgH != g0.msgH-3 || g.inY != g0.inY-3 || g.msgY != g0.msgY {
		t.Fatalf("la escritura crece hacia arriba y los mensajes ceden: %+v", g)
	}
	scr := hs.want("› uno", "  dos", "  tres", "  cuatro", "[adjuntar]")
	t.Log("\n" + scr)
	checkFrame(t, hs.m, "escritura de 4 líneas")
	// Hit-testing follows: the input region covers its rows, the button stays
	// on the last one and the message area ends above.
	in := hs.region(rgInput, 0, 0)
	if in.y != g.inY || in.h != 4 || in.y+in.h != hs.m.h-1 {
		t.Fatalf("región de la escritura: %+v", in)
	}
	if a := hs.region(rgAttachBtn, 0, 0); a != attach0 {
		t.Fatalf("[adjuntar] no debía moverse: %+v, antes %+v", a, attach0)
	}
	area := hs.region(rgMsgArea, 0, 0)
	if area.y+area.h != g.inY-2 {
		t.Fatalf("el área de mensajes termina sobre la línea de estado: %+v", area)
	}
	hs.click(in.x+4, in.y) // first row of the input, a message row before
	if hs.m.focus != focusInput {
		t.Fatal("el clic en la primera fila de la escritura debía enfocarla")
	}
	// The newest message is still in view, just above.
	if !strings.Contains(hs.screen(), "▤ notas.pdf · 220 KB") {
		t.Fatalf("el último mensaje debía seguir a la vista\n%s", hs.screen())
	}

	// It grows up to maxInputRows and then scrolls.
	for i := 0; i < 6; i++ {
		hs.key("ctrl+j")
		hs.typeText(fmt.Sprintf("más %d", i))
	}
	g = hs.m.geom()
	if g.inH != maxInputRows || g.msgH != g0.msgH-(maxInputRows-1) {
		t.Fatalf("la escritura no pasa de %d filas: %+v", maxInputRows, g)
	}
	scr = hs.want("  más 5", "  más 2")
	if strings.Contains(scr, "› uno") {
		t.Fatalf("con más líneas de las que caben se desplaza\n%s", scr)
	}
	checkFrame(t, hs.m, "escritura al máximo")

	// Tabs would be dropped by the server: they are sent as spaces.
	hs.run(hs.send(tea.PasteMsg{Content: "\tsangrado"}))
	if v := hs.m.outgoing(); strings.Contains(v, "\t") || !strings.HasSuffix(v, "más 5    sangrado") {
		t.Fatalf("los tabuladores se envían como espacios: %q", v)
	}
	for i := 0; i < len("    sangrado"); i++ {
		hs.key("backspace")
	}

	// Enter sends everything, line breaks included, and it shrinks back.
	hs.key("enter")
	want := "send 1 uno\ndos\ntres\ncuatro\nmás 0\nmás 1\nmás 2\nmás 3\nmás 4\nmás 5"
	if hs.fb.last("send") != want || hs.m.input.Value() != "" {
		t.Fatalf("enter envía todo el texto: %q", hs.fb.last("send"))
	}
	if g := hs.m.geom(); g != g0 {
		t.Fatalf("tras enviar vuelve a una línea: %+v", g)
	}

	// Pasted text keeps its line breaks, also when the focus was elsewhere.
	hs.key("tab")
	hs.run(hs.send(tea.PasteMsg{Content: "pegado uno\npegado dos\r\npegado tres"}))
	if hs.m.focus != focusInput || hs.m.input.Value() != "pegado uno\npegado dos\npegado tres" || hs.m.geom().inH != 3 {
		t.Fatalf("lo pegado conserva los saltos: %q (%d filas)", hs.m.input.Value(), hs.m.geom().inH)
	}
	// A long line wraps and counts as rows too.
	hs.m.setInput(strings.Repeat("palabra ", 12))
	if hs.m.geom().inH < 2 {
		t.Fatalf("una línea larga ocupa varias filas: %+v", hs.m.geom())
	}
	checkFrame(t, hs.m, "línea larga")
	hs.m.setInput("")

	// Bubbles show the line breaks; previews and quotes flatten them.
	hs.ev(proto.EvMessage, "", proto.Message{ID: 20, Conv: 1, From: 2, FromName: "ana", Text: "primera\n\ntercera línea", At: at(14, 4)})
	hs.ev(proto.EvMessage, "", proto.Message{ID: 21, Conv: 1, From: 1, FromName: "eddy", Text: "vale", At: at(14, 5),
		Reply: &proto.Reply{ID: 20, From: 2, FromName: "ana", Text: "primera\n\ntercera línea"}})
	hs.ev(proto.EvMessage, "", proto.Message{ID: 22, Conv: 1, From: 2, FromName: "ana", Text: "arriba\nabajo", At: at(14, 6)})
	scr = hs.want("▎ primera tercera línea", "ana: arriba abajo", "abajo  14:06")
	lines := strings.Split(messagesPart(scr), "\n")
	for i, l := range lines {
		if strings.Contains(l, "tercera línea  14:04") {
			if !strings.Contains(lines[i-2], "primera") || strings.Trim(lines[i-1], " │") != "" {
				t.Fatalf("la burbuja conserva los saltos, también la línea en blanco:\n%s", strings.Join(lines[i-2:i+1], "\n"))
			}
			return
		}
	}
	t.Fatalf("no se ve el mensaje de varias líneas\n%s", scr)
}

// The layout holds at every size with a tall input and a composing bar.
func TestMultilineInputSmallWindows(t *testing.T) {
	for _, size := range [][2]int{{20, 8}, {24, 9}, {34, 10}, {40, 12}, {60, 14}, {80, 24}, {120, 40}} {
		hs := newMain(t, size[0], size[1], false)
		hs.history(1, false, quoted()...)
		hs.m.setInput("uno\ndos\ntres\ncuatro\ncinco\nseis\nsiete")
		hs.m.startReply(hs.m.cur().msgs[0])
		hs.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		what := fmt.Sprintf("escritura alta en %dx%d", size[0], size[1])
		checkFrame(t, hs.m, what)
		g := hs.m.geom()
		if g.msgH < 1 || g.inH < 1 || g.inH > maxInputRows || g.inY+g.inH != g.bodyY+g.bodyH || g.msgY+g.msgH+2+g.barH != g.inY {
			t.Fatalf("%s: reparto imposible %+v", what, g)
		}
		if in := hs.region(rgInput, 0, 0); in.h != g.inH || in.y != g.inY {
			t.Fatalf("%s: región de la escritura %+v, geometría %+v", what, in, g)
		}
		hs.key("tab", "tab")
		checkFrame(t, hs.m, what+" (mensajes)")
		hs.m.startEdit(hs.m.cur().msgs[1])
		checkFrame(t, hs.m, what+" (editando)")
	}
}

// ---- 4. Read receipts ----

func TestReadReceipts(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	// A DM: the peer's mark decides.
	hs.ev(proto.EvConv, "", proto.Conversation{ID: 4, Kind: proto.KindDM, Peer: 2, Members: 2, Joined: true,
		Reads: []proto.ReadMark{{User: 2, Msg: 30}}})
	hs.clickRegion(rgSideConv, 4, 0)
	hs.history(4, false,
		proto.Message{ID: 30, Conv: 4, From: 1, FromName: "eddy", Text: "leído", At: at(12, 30)},
		proto.Message{ID: 31, Conv: 4, From: 2, FromName: "ana", Text: "sí", At: at(12, 31)},
		proto.Message{ID: 32, Conv: 4, From: 1, FromName: "eddy", Text: "pendiente", At: at(12, 32)},
	)
	scr := hs.want("leído  12:30 ✓✓", "pendiente  12:32 ✓", "sí  12:31")
	if strings.Contains(scr, "pendiente  12:32 ✓✓") || strings.Contains(scr, "sí  12:31 ✓") {
		t.Fatalf("solo lo que el otro ya leyó lleva ✓✓, y solo los mensajes propios llevan marca\n%s", scr)
	}
	// The read state has its own colour.
	raw := strings.Join(hs.m.render(), "\n")
	if !strings.Contains(raw, stRead.Render(" ✓✓")) || !strings.Contains(raw, stMineMeta.Render(" ✓")) {
		t.Error("✓✓ debía ir en el color de leído y ✓ en el normal")
	}
	// EvRead moves the mark forward, never back.
	hs.ev(proto.EvRead, "", proto.ReadEvent{Conv: 4, User: 2, Msg: 32})
	hs.want("pendiente  12:32 ✓✓")
	hs.ev(proto.EvRead, "", proto.ReadEvent{Conv: 4, User: 2, Msg: 5})
	hs.want("pendiente  12:32 ✓✓")
	// A new own message starts as sent.
	hs.ev(proto.EvMessage, "", proto.Message{ID: 33, Conv: 4, From: 1, FromName: "eddy", Text: "otra", At: at(12, 33)})
	if scr := hs.want("otra  12:33 ✓"); strings.Contains(scr, "otra  12:33 ✓✓") {
		t.Fatal("un mensaje nuevo todavía no está leído")
	}

	// A group: every other member must have reached it.
	hs.ev(proto.EvConv, "", proto.Conversation{ID: 3, Kind: proto.KindGroup, Name: "equipo", Members: 3, Joined: true,
		Reads: []proto.ReadMark{{User: 2, Msg: 40}, {User: 3, Msg: 0}}})
	hs.clickRegion(rgSideConv, 3, 0)
	hs.history(3, false, proto.Message{ID: 40, Conv: 3, From: 1, FromName: "eddy", Text: "equipo?", At: at(13, 0)})
	if scr := hs.want("equipo?  13:00 ✓"); strings.Contains(scr, "✓✓") {
		t.Fatalf("con un miembro sin leer sigue en ✓\n%s", scr)
	}
	hs.ev(proto.EvRead, "", proto.ReadEvent{Conv: 3, User: 3, Msg: 40})
	hs.want("equipo?  13:00 ✓✓")
	// Someone whose mark never arrived counts as not having read.
	hs.ev(proto.EvConv, "", proto.Conversation{ID: 3, Kind: proto.KindGroup, Name: "equipo", Members: 4, Joined: true,
		Reads: []proto.ReadMark{{User: 2, Msg: 40}, {User: 3, Msg: 40}}})
	if strings.Contains(hs.screen(), "✓✓") {
		t.Fatal("falta la marca de un miembro: no está leído por todos")
	}
	// A mark for a member not listed yet is added.
	hs.ev(proto.EvRead, "", proto.ReadEvent{Conv: 3, User: 9, Msg: 40})
	hs.want("equipo?  13:00 ✓✓")

	// general: members who never read keep it at ✓, which is expected.
	hs.clickRegion(rgSideConv, 1, 0)
	hs.history(1, false, sampleMessages()...)
	if scr := hs.want("sí, corriendo en local  14:02 ✓"); strings.Contains(scr, "✓✓") {
		t.Fatal("en general sin marcas de lectura se queda en ✓")
	}
	hs.ev(proto.EvRead, "", proto.ReadEvent{Conv: 999, User: 2, Msg: 1}) // unknown chat: ignored
}

// CmdRead goes out only when the user actually sees the messages: the chat
// is open, at the bottom, and the terminal window has the focus.
func TestReadMarkNeedsFocus(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	hs.history(1, false, sampleMessages()...)
	if !hs.fb.has("read 1 12") {
		t.Fatalf("al abrir y ver el chat se marca leído: %v", hs.fb.calls)
	}
	hs.send(tea.BlurMsg{})
	hs.ev(proto.EvMessage, "", proto.Message{ID: 13, Conv: 1, From: 2, FromName: "ana", Text: "¿estás?", At: at(14, 4)})
	if hs.fb.has("read 1 13") || hs.m.cur().Unread != 1 {
		t.Fatalf("con la ventana sin foco no se marca leído y cuenta como no leído: %v unread=%d", hs.fb.calls, hs.m.cur().Unread)
	}
	if v := hs.m.View(); v.WindowTitle != "(4) termchat" {
		t.Fatalf("el título cuenta lo no visto: %q", v.WindowTitle)
	}
	hs.send(tea.FocusMsg{})
	if !hs.fb.has("read 1 13") || hs.m.cur().Unread != 0 {
		t.Fatalf("al volver el foco se marca leído: %v", hs.fb.calls)
	}
	// Scrolled up: not seen either.
	hs.history(1, false, manyMessages(60, 100)...)
	hs.m.scrollMsgs(10)
	hs.ev(proto.EvMessage, "", proto.Message{ID: 500, Conv: 1, From: 2, FromName: "ana", Text: "abajo", At: at(14, 5)})
	if hs.fb.has("read 1 500") || hs.m.cur().Unread != 1 {
		t.Fatal("con el historial desplazado no se marca leído")
	}
	hs.key("pgdown", "pgdown", "pgdown", "pgdown", "pgdown")
	if !hs.fb.has("read 1 500") {
		t.Fatalf("al llegar al final se marca leído: %v", hs.fb.calls)
	}
	// Another chat is never marked by a message arriving.
	hs.ev(proto.EvMessage, "", proto.Message{ID: 501, Conv: 2, From: 2, FromName: "ana", Text: "en dev", At: at(14, 5)})
	if hs.fb.has("read 2 501") {
		t.Fatal("un chat que no está abierto no se marca leído")
	}
	// Our own mark moved from another device clears the count here.
	if hs.m.convs[2].Unread != 4 {
		t.Fatalf("dev debía tener 4 sin leer: %d", hs.m.convs[2].Unread)
	}
	hs.ev(proto.EvRead, "", proto.ReadEvent{Conv: 2, User: 1, Msg: 9})
	if hs.m.convs[2].Unread != 4 {
		t.Fatal("una marca propia anterior al último mensaje no limpia el contador")
	}
	hs.ev(proto.EvRead, "", proto.ReadEvent{Conv: 2, User: 1, Msg: 501})
	if hs.m.convs[2].Unread != 0 || len(hs.m.convs[2].Reads) != 0 {
		t.Fatalf("leído en otro dispositivo: unread=%d reads=%v", hs.m.convs[2].Unread, hs.m.convs[2].Reads)
	}
}

// ---- 5. Search ----

func searchResults() []proto.Message {
	return []proto.Message{
		{ID: 11, Conv: 1, From: 1, FromName: "eddy", Text: "sí, corriendo en local", At: at(14, 2)},
		{ID: 9, Conv: 2, From: 2, FromName: "ana", Text: "primera línea\nel CORREO llegó", At: at(13, 0)},
		{ID: 7, Conv: 4, From: 2, FromName: "ana", File: &proto.File{ID: 3, Name: "correos.csv", Size: 10}, At: at(9, 0)},
	}
}

func TestSearchDialogFlow(t *testing.T) {
	hs := newMain(t, 100, 30, false)
	hs.history(1, true, sampleMessages()...)

	hs.key("ctrl+f")
	d := hs.dlg(dlgSearch)
	scr := hs.want("Buscar mensajes", "Buscar en general (ctrl+t: en todos los chats)", "Escribe al menos 2 caracteres", "[ en: este chat ]", "[ cerrar ]")
	t.Log("\n" + scr)
	checkFrame(t, hs.m, "buscar")
	if d.focus != dfInput {
		t.Fatal("el foco empieza en el texto")
	}
	// Too short: said in the dialog, nothing is asked.
	hs.typeText("c")
	hs.key("enter")
	if d.err == "" || hs.fb.last("search") != "" {
		t.Fatalf("una letra no basta: %q %v", d.err, hs.fb.calls)
	}
	hs.typeText("orr")
	hs.key("enter")
	if got := hs.fb.last("search"); got != `search "corr" conv=1 before=0 limit=30` {
		t.Fatalf("búsqueda en este chat: %q", got)
	}
	hs.want("buscando…")
	hs.key("enter") // one request at a time
	if n := len(hs.fb.calls); hs.fb.calls[n-2] == hs.fb.calls[n-1] {
		t.Fatal("mientras busca no se repite la petición")
	}
	hs.ev(proto.EvSearch, hs.fb.lastRef(), proto.SearchData{Query: "corr", Conv: 1, Messages: searchResults()[:1]})
	scr = hs.want("Resultados de «corr»", "sí, corriendo en local", "general · Tú · 14:02")
	hs.wantNot("cargar más", "buscando…")
	if d.focus != dfList || d.sel != 0 || len(d.items) != 1 {
		t.Fatalf("con resultados el foco pasa a la lista: focus=%d sel=%d", d.focus, d.sel)
	}

	// Scope: ctrl+t (also while typing) or the button; the search is repeated.
	hs.key("ctrl+t")
	if got := hs.fb.last("search"); got != `search "corr" conv=0 before=0 limit=30` || !d.search.all {
		t.Fatalf("ctrl+t busca en todos: %q", got)
	}
	hs.ev(proto.EvSearch, hs.fb.lastRef(), proto.SearchData{Query: "corr", Messages: searchResults(), More: true, Next: 5})
	scr = hs.want("Buscar en todos tus chats (ctrl+t: solo en general)", "[ en: todos ]", "[ cargar más ]", "hay más",
		"sí, corriendo en local", "general · Tú · 14:02",
		"el CORREO llegó", "dev · ana · 13:00",
		"▤ correos.csv", "ana · ana · 09:00")
	t.Log("\n" + scr)
	checkFrame(t, hs.m, "resultados")
	hs.wantNot("primera línea")
	// Newest first, as the server sent them.
	if d.items[0].id != 11 || d.items[1].id != 9 || d.items[2].id != 7 {
		t.Fatalf("orden de los resultados: %+v", d.items)
	}
	// The match is highlighted in the row.
	raw := strings.Join(hs.m.render(), "\n")
	if !strings.Contains(raw, stPanel.Foreground(cAmber).Bold(true).Underline(true).Render("CORR")) {
		t.Error("la coincidencia debía ir resaltada")
	}

	// Cargar más: continues from Next and appends.
	hs.clickButton("cargar más")
	if got := hs.fb.last("search"); got != `search "corr" conv=0 before=5 limit=30` {
		t.Fatalf("cargar más: %q", got)
	}
	hs.ev(proto.EvSearch, hs.fb.lastRef(), proto.SearchData{Query: "corr",
		Messages: []proto.Message{{ID: 2, Conv: 1, From: 3, FromName: "luis", Text: "el corrector", At: at(8, 0)}}})
	if len(d.items) != 4 || d.items[3].id != 2 || d.sel != 3 || d.focus != dfList {
		t.Fatalf("los nuevos resultados se añaden y quedan elegidos: %d items, sel=%d", len(d.items), d.sel)
	}
	hs.wantNot("cargar más")
	hs.want("el corrector", "general · luis · 08:00")

	// Enter on a result of another chat: it opens there and goes to it.
	hs.key("up", "up") // the one in dev
	hs.fb.calls = nil
	hs.key("enter")
	if hs.m.dialog != nil || hs.m.current != 2 || hs.m.jump == nil || !hs.fb.has("history 2 before=0 limit=50") {
		t.Fatalf("enter abre el chat del resultado: current=%d %v", hs.m.current, hs.fb.calls)
	}
	hs.history(2, false, proto.Message{ID: 8, Conv: 2, From: 3, FromName: "luis", Text: "antes", At: at(12, 0)},
		searchResults()[1])
	c := hs.m.cur()
	if hs.m.jump != nil || c.sel != 1 || hs.m.focus != focusMessages || !hs.m.flashing(2, 9) {
		t.Fatalf("al cargar el chat el resultado queda elegido y resaltado: sel=%d", c.sel)
	}
	hs.want("el CORREO llegó")

	// A click on a result in the open chat that is not loaded: it pages back.
	hs.clickRegion(rgSideConv, 1, 0)
	hs.clickRegion(rgSearchBtn, 0, 0)
	d = hs.dlg(dlgSearch)
	hs.typeText("viejo")
	hs.key("enter")
	hs.ev(proto.EvSearch, hs.fb.lastRef(), proto.SearchData{Query: "viejo", Conv: 1,
		Messages: []proto.Message{{ID: 3, Conv: 1, From: 3, FromName: "luis", Text: "un mensaje viejo", At: at(7, 0)}}})
	hs.fb.calls = nil
	hs.clickRegion(rgDlgItem, 0, 0)
	if hs.m.dialog != nil || hs.fb.last("history") != "history 1 before=10 limit=200" {
		t.Fatalf("el clic en un resultado antiguo pagina hacia atrás: %v", hs.fb.calls)
	}
	// It cannot be reached: a notice says so.
	hs.history(1, false, proto.Message{ID: 5, Conv: 1, From: 3, FromName: "luis", Text: "otro", At: at(7, 1)})
	hs.want("No se llegó al mensaje: ya no existe.")

	// Nothing found; an error from the server; offline.
	hs.key("ctrl+f")
	d = hs.dlg(dlgSearch)
	hs.typeText("zzz")
	hs.key("enter")
	hs.ev(proto.EvSearch, hs.fb.lastRef(), proto.SearchData{Query: "zzz", Conv: 1})
	hs.want("Sin resultados para «zzz».")
	if d.focus != dfInput {
		t.Fatal("sin resultados el foco sigue en el texto")
	}
	hs.key("enter")
	hs.ev(proto.EvError, hs.fb.lastRef(), proto.ErrorData{Code: proto.ErrBadRequest, Message: "consulta inválida"})
	hs.want("consulta inválida")
	if d.ref != "" || d.busy != "" {
		t.Fatal("tras un error se puede volver a buscar")
	}
	hs.fb.offline = true
	hs.key("enter")
	hs.want("sin conexión con el servidor")
	hs.fb.offline = false
	// More to scan but nothing yet: the list says how to continue.
	// An empty page with More set is not the end (the server scans a bounded
	// stretch per request): the next ones are asked for without a click, a
	// few times, and then the list says how to go on.
	hs.key("enter")
	hs.fb.calls = nil
	next := int64(900)
	for i := 0; i < searchAuto+3 && d.ref != ""; i++ {
		hs.ev(proto.EvSearch, hs.fb.lastRef(), proto.SearchData{Query: "zzz", Conv: 1, More: true, Next: next})
		next -= 100
	}
	if len(hs.fb.calls) != searchAuto || hs.fb.last("search") != `search "zzz" conv=1 before=500 limit=30` || d.ref != "" {
		t.Fatalf("las páginas vacías se siguen solas, con límite: %v", hs.fb.calls)
	}
	hs.want("quedan mensajes más antiguos", "[ cargar más ]")
	// The button continues from there, and a page with a result ends it.
	hs.clickButton("cargar más")
	if hs.fb.last("search") != `search "zzz" conv=1 before=400 limit=30` {
		t.Fatalf("cargar más sigue desde Next: %q", hs.fb.last("search"))
	}
	hs.ev(proto.EvSearch, hs.fb.lastRef(), proto.SearchData{Query: "zzz", Conv: 1, More: true, Next: 300})
	hs.ev(proto.EvSearch, hs.fb.lastRef(), proto.SearchData{Query: "zzz", Conv: 1,
		Messages: []proto.Message{{ID: 250, Conv: 1, From: 2, FromName: "ana", Text: "zzz al fin", At: at(6, 0)}}})
	if len(d.items) != 1 || d.focus != dfList || d.ref != "" {
		t.Fatalf("tras páginas vacías llega el resultado: %d", len(d.items))
	}
	hs.want("zzz al fin")
	hs.wantNot("cargar más")
	hs.key("esc")
	if hs.m.dialog != nil {
		t.Fatal("Esc cierra la búsqueda")
	}

	// Reachable from the menus too.
	hs.key("ctrl+s")
	hs.clickMenu("Buscar mensajes…")
	hs.dlg(dlgSearch)
	hs.key("esc")
	r := hs.region(rgSideConv, 3, 0)
	hs.rightClick(r.x+3, r.y)
	hs.clickMenu("Buscar en este chat…")
	if d := hs.dlg(dlgSearch); d.search.conv != 3 || d.search.all {
		t.Fatalf("la búsqueda del menú de un chat es en ese chat: %+v", d.search)
	}
	hs.want("Buscar en equipo")
}

func TestSearchDialogShapes(t *testing.T) {
	for _, size := range [][2]int{{20, 8}, {30, 10}, {45, 12}, {62, 16}, {100, 30}, {160, 50}} {
		hs := newMain(t, size[0], size[1], false)
		hs.key("ctrl+f")
		hs.typeText("corr")
		hs.key("enter")
		var many []proto.Message
		for i := 0; i < 40; i++ {
			many = append(many, proto.Message{ID: int64(900 - i), Conv: 1, From: 2, FromName: "ana",
				Text: strings.Repeat("relleno ", i%7) + "el correo número " + fmt.Sprint(i) + strings.Repeat(" y más texto", 6), At: at(10, i)})
		}
		hs.ev(proto.EvSearch, hs.fb.lastRef(), proto.SearchData{Query: "corr", Conv: 1, Messages: many, More: true, Next: 800})
		checkFrame(t, hs.m, fmt.Sprintf("resultados en %dx%d", size[0], size[1]))
		hs.key("end", "down")
		checkFrame(t, hs.m, fmt.Sprintf("final de resultados en %dx%d", size[0], size[1]))
	}
	// Without a chat the scope is fixed.
	hs := newMain(t, 80, 24, false)
	hs.m.showSearch(0)
	d := hs.dlg(dlgSearch)
	hs.want("Buscar en todos tus chats")
	hs.wantNot("ctrl+t", "[ en:")
	hs.typeText("hola")
	hs.key("ctrl+t", "enter")
	if !d.search.all || hs.fb.last("search") != `search "hola" conv=0 before=0 limit=30` {
		t.Fatalf("sin chat se busca en todos: %q", hs.fb.last("search"))
	}
}

func TestMatchLineAndHighlight(t *testing.T) {
	for _, tc := range []struct {
		text, query, line, match string
	}{
		{"hola mundo", "MUN", "hola mundo", "mun"},
		{"uno\nel camión llegó\ntres", "camion", "el camión llegó", "camión"},
		{"ÁRBOL grande", "árbol", "ÁRBOL grande", "ÁRBOL"},
		{"la niña", "nina", "la niña", "niña"},
		{"sin coincidencia\naquí", "xyz", "sin coincidencia aquí", ""},
		{"con \x1b[31mcolor\x07", "color", "con [31mcolor", "color"},
	} {
		line, from, to := matchLine(tc.text, tc.query)
		got := ""
		if from >= 0 {
			got = string(line[from:to])
		}
		if string(line) != tc.line || got != tc.match {
			t.Errorf("matchLine(%q, %q) = %q, coincidencia %q", tc.text, tc.query, string(line), got)
		}
	}
	// The match stays in view however long the line and narrow the row.
	long := []rune(strings.Repeat("palabras antes ", 10) + "AGUJA" + strings.Repeat(" y después", 10))
	from := strings.Index(string(long), "AGUJA")
	for _, w := range []int{8, 12, 20, 40, 400} {
		out := highlight(long, from, from+5, w, stPanel)
		if width(out) != w {
			t.Errorf("highlight a %d celdas mide %d", w, width(out))
		}
		if !strings.Contains(out, stPanel.Foreground(cAmber).Bold(true).Underline(true).Render("AGUJA")) {
			t.Errorf("a %d celdas la coincidencia no queda a la vista: %q", w, out)
		}
	}
	if out := highlight([]rune("corto"), -1, -1, 10, stPanel); width(out) != 10 {
		t.Errorf("sin coincidencia también mide lo pedido: %d", width(out))
	}
}

// ---- 6. Mute one chat ----

func mutedDev(on bool) proto.Conversation {
	return proto.Conversation{ID: 2, Kind: proto.KindChannel, Name: "dev", Members: 4, Joined: true, Unread: 3, Muted: on,
		Last: &proto.Message{ID: 9, Conv: 2, From: 2, FromName: "ana", Text: "listo el deploy", At: at(13, 0)}}
}

func TestMuteChat(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	// From the chat's menu.
	r := hs.region(rgSideConv, 2, 0)
	hs.rightClick(r.x+3, r.y)
	if !contains(hs.menuLabels(), "Silenciar") || contains(hs.menuLabels(), "Quitar silencio") {
		t.Fatalf("menú de un chat con sonido: %v", hs.menuLabels())
	}
	hs.clickMenu("Silenciar")
	if hs.fb.last("mute") != "mute 2 true" {
		t.Fatalf("Silenciar debía enviar CmdMute: %v", hs.fb.calls)
	}
	// Nothing changes until the server says so: the state is the server's.
	if hs.m.convs[2].Muted {
		t.Fatal("el estado llega del servidor")
	}
	hs.ev(proto.EvConv, hs.fb.lastRef(), mutedDev(true))
	scr := hs.want("dev silenciado: no sonará ni avisará")
	t.Log("\n" + scr)
	row := rows(scr, "◆ dev")
	if len(row) != 1 || !strings.Contains(row[0], "◆ dev") || !strings.Contains(row[0], markMuted+" 13:00") {
		t.Fatalf("un chat silenciado lleva su marca en la lista: %q", row)
	}
	if n := strings.Count(scr, markMuted+" "); n != 1 {
		t.Fatalf("solo el chat silenciado lleva la marca (%d)", n)
	}
	checkFrame(t, hs.m, "chat silenciado")

	// It still counts unread, but never rings, never notifies, and stays out
	// of the window title.
	hs.m.bellAt = time.Time{}
	hs.ev(proto.EvMessage, "", proto.Message{ID: 50, Conv: 2, From: 2, FromName: "ana", Text: "¿alguien?", At: at(14, 4)})
	if hs.m.convs[2].Unread != 4 || !hs.m.bellAt.IsZero() || hs.m.bellPending || len(hs.notices) != 0 {
		t.Fatalf("silenciado: cuenta sin sonar ni avisar: unread=%d bell=%v avisos=%v", hs.m.convs[2].Unread, hs.m.bellAt, hs.notices)
	}
	if !strings.Contains(rows(hs.screen(), "ana: ¿alguien?")[0], " 4 ") {
		t.Fatalf("el contador de no leídos sigue a la vista\n%s", hs.screen())
	}
	if hs.m.unreadTotal() != 0 || hs.m.View().WindowTitle != "termchat" {
		t.Fatalf("lo silenciado no cuenta en el título: %q", hs.m.View().WindowTitle)
	}
	hs.ev(proto.EvMessage, "", proto.Message{ID: 51, Conv: 4, From: 2, FromName: "ana", Text: "por privado", At: at(14, 4)})
	if hs.m.bellAt.IsZero() || len(hs.notices) != 1 || hs.m.View().WindowTitle != "(1) termchat" {
		t.Fatalf("los demás chats siguen sonando y contando: %v %q", hs.notices, hs.m.View().WindowTitle)
	}
	// The open chat shows it in its header.
	hs.clickRegion(rgSideConv, 2, 0)
	hs.send(tea.WindowSizeMsg{Width: 100, Height: 24})
	hs.want("dev · 4 miembros · silenciado")
	hs.send(tea.WindowSizeMsg{Width: 80, Height: 24})
	hs.want("dev · 4 miembros")

	// Unmute: keyboard, s on the chosen chat of the list.
	hs.key("tab")
	if hs.m.focus != focusSidebar || hs.m.sideSel != 2 {
		t.Fatalf("tab va a la lista con el chat abierto elegido: %d", hs.m.sideSel)
	}
	hs.key("m")
	if !contains(hs.menuLabels(), "Quitar silencio") || contains(hs.menuLabels(), "Silenciar") {
		t.Fatalf("menú de un chat silenciado: %v", hs.menuLabels())
	}
	hs.key("esc", "s")
	if hs.fb.last("mute") != "mute 2 false" {
		t.Fatalf("s debía quitar el silencio: %q", hs.fb.last("mute"))
	}
	un := mutedDev(false)
	un.Unread = 0
	hs.ev(proto.EvConv, hs.fb.lastRef(), un)
	hs.want("dev vuelve a sonar y avisar")
	hs.wantNot(markMuted+" ", "silenciado")

	// f3: the open chat, from anywhere. Muted on another device: same event.
	hs.key("f3")
	if hs.fb.last("mute") != "mute 2 true" {
		t.Fatalf("f3 silencia el chat abierto: %q", hs.fb.last("mute"))
	}
	hs.ev(proto.EvConv, "", mutedDev(true))
	if !hs.m.convs[2].Muted {
		t.Fatal("el silencio hecho en otro dispositivo se aplica aquí")
	}
	// Offline: said, nothing pending.
	hs.fb.offline = true
	hs.key("f3")
	hs.want("sin conexión con el servidor")
	// F2 is still the global switch.
	hs.fb.offline = false
	hs.key("f2")
	hs.m.bellAt = time.Time{}
	hs.notices = nil
	hs.ev(proto.EvMessage, "", proto.Message{ID: 52, Conv: 4, From: 2, FromName: "ana", Text: "nada", At: at(14, 5)})
	if !hs.m.muted || !hs.m.bellAt.IsZero() || len(hs.notices) != 0 {
		t.Fatal("f2 apaga el sonido y los avisos de todo")
	}
}

// A narrow chat list keeps the name readable: the time goes first, then the
// mute marker.
func TestMuteMarkerNarrow(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	hs.ev(proto.EvConv, "", mutedDev(true))
	c := hs.m.convs[2]
	for w := 6; w < 40; w++ {
		l1, l2 := hs.m.chatRow(c, w)
		if width(l1) != w || width(l2) != w {
			t.Fatalf("fila de %d celdas: %d y %d", w, width(l1), width(l2))
		}
	}
}

// ---- 7. Desktop notifications ----

func TestDesktopNotification(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	id := int64(100)
	// got delivers a message with a clear rate limit and returns the new notices.
	got := func(msg proto.Message) []string {
		t.Helper()
		hs.m.bellAt = time.Time{}
		hs.notices = nil
		id++
		msg.ID, msg.At = id, at(15, 0)
		hs.ev(proto.EvMessage, "", msg)
		return hs.notices
	}
	one := func(msg proto.Message, want string) {
		t.Helper()
		if n := got(msg); len(n) != 1 || n[0] != want {
			t.Errorf("aviso %q, se esperaba %q", n, want)
		}
	}
	none := func(msg proto.Message, why string) {
		t.Helper()
		if n := got(msg); len(n) != 0 {
			t.Errorf("%s: %q", why, n)
		}
	}
	// Title: sender, and the group; body: the text on one line, cut short.
	one(proto.Message{Conv: 2, From: 2, FromName: "ana", Text: "hola\n  a todos"}, "ana en dev | hola a todos")
	one(proto.Message{Conv: 4, From: 2, FromName: "ana", Text: "por privado"}, "ana | por privado")
	one(proto.Message{Conv: 5, From: 3, FromName: "luis", File: &proto.File{ID: 1, Name: "plano final.pdf", Size: 9}}, "luis | plano final.pdf")
	long := got(proto.Message{Conv: 4, From: 2, FromName: "ana", Text: strings.Repeat("palabra ", 60)})
	if len(long) != 1 || len([]rune(long[0])) > len("ana | ")+noticeBodyLen || !strings.HasSuffix(long[0], "…") {
		t.Errorf("un texto largo se corta: %q", long)
	}
	// Same conditions as the bell.
	none(proto.Message{Conv: 1, From: 2, FromName: "ana", Text: "aquí"}, "el chat abierto y a la vista no avisa")
	none(proto.Message{Conv: 4, From: 1, FromName: "eddy", Text: "mío"}, "un mensaje propio no avisa")
	hs.send(tea.BlurMsg{})
	one(proto.Message{Conv: 1, From: 2, FromName: "ana", Text: "¿sigues?"}, "ana en general | ¿sigues?")
	hs.send(tea.FocusMsg{})
	// Rate limit shared with the bell: a burst is one notification.
	hs.m.bellAt = time.Time{}
	hs.notices = nil
	for i := 0; i < 5; i++ {
		id++
		hs.ev(proto.EvMessage, "", proto.Message{ID: id, Conv: 4, From: 2, FromName: "ana", Text: fmt.Sprint("ráfaga ", i), At: at(15, 1)})
	}
	if len(hs.notices) != 1 || hs.notices[0] != "ana | ráfaga 0" {
		t.Errorf("una ráfaga avisa una vez: %q", hs.notices)
	}
	hs.now = hs.now.Add(bellEvery + time.Second)
	id++
	hs.ev(proto.EvMessage, "", proto.Message{ID: id, Conv: 4, From: 2, FromName: "ana", Text: "más tarde", At: at(15, 2)})
	if len(hs.notices) != 2 {
		t.Errorf("pasado el intervalo vuelve a avisar: %q", hs.notices)
	}

	// Untrusted text: nothing that could drive the terminal survives.
	evil := got(proto.Message{Conv: 4, From: 2, FromName: "ana\x1b]0;x\a", Text: "uno\x1b]52;c;ZXZpbA==\a\ndos\u009b31m\u202e\ttres\x00"})
	if len(evil) != 1 {
		t.Fatalf("aviso con texto hostil: %q", evil)
	}
	for _, r := range evil[0] {
		if unicode.IsControl(r) || r == '\u202e' {
			t.Fatalf("el aviso conserva caracteres de control: %q", evil[0])
		}
	}
	if evil[0] != "ana]0;x | uno]52;c;ZXZpbA== dos31m tres" {
		t.Errorf("texto saneado inesperado: %q", evil[0])
	}

	// The switch lives in the session menu and is saved.
	var saved []bool
	hs.m.opts.SaveNotify = func(on bool) error { saved = append(saved, on); return nil }
	hs.key("ctrl+s")
	hs.clickMenu("Desactivar notificaciones de escritorio")
	hs.want("Notificaciones de escritorio: apagadas")
	if hs.m.notifyOn || len(saved) != 1 || saved[0] {
		t.Fatalf("el ajuste debía apagarse y guardarse: %v", saved)
	}
	none(proto.Message{Conv: 4, From: 2, FromName: "ana", Text: "sin aviso"}, "apagadas no avisan")
	if hs.m.bellAt.IsZero() {
		t.Error("la campana no depende del ajuste de notificaciones")
	}
	hs.key("ctrl+s")
	if !contains(hs.menuLabels(), "Activar notificaciones de escritorio") {
		t.Fatalf("el menú refleja el ajuste: %v", hs.menuLabels())
	}
	hs.m.opts.SaveNotify = func(bool) error { return errors.New("disco lleno") }
	hs.key("down", "down", "down", "enter") // by keyboard: the fourth entry
	if !hs.m.notifyOn {
		t.Fatalf("se enciende aunque no se pueda guardar")
	}
	hs.want("No se pudo guardar el ajuste: disco lleno")
	one(proto.Message{Conv: 4, From: 2, FromName: "ana", Text: "otra vez"}, "ana | otra vez")
}

func TestNotificationSettingAtStart(t *testing.T) {
	var notices []string
	build := func(opts Options) *harness {
		hs := &harness{t: t, fb: &fakeBackend{server: "localhost:8443"}, now: testNow}
		opts.Resume, opts.ResumeUser = hs.fb, "eddy"
		opts.Connect = func(string) Backend { return hs.fb }
		opts.Now = func() time.Time { return hs.now }
		opts.Notifier = func(title, body string) tea.Cmd { notices = append(notices, title); return nil }
		hs.m = New(opts)
		hs.m.Init()
		hs.send(tea.WindowSizeMsg{Width: 80, Height: 24})
		hs.ev(proto.EvReady, "", readyData(false))
		hs.ev(proto.EvMessage, "", proto.Message{ID: 90, Conv: 4, From: 2, FromName: "ana", Text: "hola", At: at(15, 0)})
		return hs
	}
	if build(Options{}); len(notices) != 1 {
		t.Fatalf("por defecto avisan: %v", notices)
	}
	notices = nil
	// Saved as off.
	hs := build(Options{NoNotify: true})
	if len(notices) != 0 || hs.m.notifyOn || hs.m.bellAt.IsZero() {
		t.Fatalf("el ajuste guardado las apaga, la campana no: %v", notices)
	}
	hs.key("ctrl+s")
	hs.clickMenu("Activar notificaciones de escritorio")
	if !hs.m.notifyOn {
		t.Fatal("se pueden volver a encender")
	}
	// Forced off by the environment: the menu says so and cannot change it.
	saved := 0
	hs = build(Options{NotifyLocked: true, SaveNotify: func(bool) error { saved++; return nil }})
	if len(notices) != 0 || hs.m.notifyOn {
		t.Fatalf("TERMCHAT_NOTIFY=0 las apaga: %v", notices)
	}
	hs.key("ctrl+s")
	hs.clickMenu("Notificaciones: apagadas por TERMCHAT_NOTIFY")
	if hs.m.notifyOn || saved != 0 {
		t.Fatal("con la variable puesta no se pueden encender")
	}
	hs.want("apagadas por la variable TERMCHAT_NOTIFY")
}

func TestNotificationSequencesAndCommands(t *testing.T) {
	hostile := "t\x1b]0;x\a;u\u009c\x07\n"
	body := "uno;dos\x1b\\\x1b]52;c;AAAA\x07 \"comillas\" 'simples' $(rm -rf) `x` <b>&"
	for _, method := range []notifyMethod{notifyOSC9, notifyOSC777} {
		seq := oscNotice(method, hostile, body)
		if !strings.HasPrefix(seq, "\x1b]") || !strings.HasSuffix(seq, "\a") {
			t.Fatalf("secuencia mal formada: %q", seq)
		}
		inner := seq[2 : len(seq)-1]
		for _, r := range inner {
			if unicode.IsControl(r) {
				t.Fatalf("la secuencia lleva un carácter de control dentro: %q", seq)
			}
		}
	}
	if got := oscNotice(notifyOSC9, "ana en dev", "hola; qué tal"); got != "\x1b]9;ana en dev: hola; qué tal\a" {
		t.Errorf("OSC 9: %q", got)
	}
	// In OSC 777 the title is a field: it cannot hold the separator.
	if got := oscNotice(notifyOSC777, "a;b", "c;d"); got != "\x1b]777;notify;a,b;c;d\a" {
		t.Errorf("OSC 777: %q", got)
	}
	if oscNotice(notifyOsascript, "a", "b") != "" || oscNotice(notifyNone, "a", "b") != "" {
		t.Error("los otros métodos no escriben secuencias")
	}

	// osascript: the script is fixed; the text only travels as arguments.
	name, args := notifyCommand(notifyOsascript, "-e ana\"", body)
	if name != "osascript" || len(args) != 9 {
		t.Fatalf("osascript: %q %q", name, args)
	}
	script := strings.Join([]string{args[1], args[3], args[5]}, "\n")
	if strings.ContainsAny(script, "\"'$`") || strings.Contains(script, "ana") || strings.Contains(script, "comillas") {
		t.Fatalf("el guion no debe contener texto ajeno: %q", script)
	}
	if args[0] != "-e" || args[2] != "-e" || args[4] != "-e" || args[6] != "termchat" || args[7] != "-e ana\"" {
		t.Fatalf("argumentos de osascript: %q", args)
	}
	if strings.ContainsRune(args[8], '\x1b') || !strings.Contains(args[8], `"comillas" 'simples' $(rm -rf)`) {
		t.Fatalf("el texto viaja tal cual, sin controles: %q", args[8])
	}
	name, args = notifyCommand(notifySend, "-t ana", body)
	if name != "notify-send" || len(args) != 4 || args[1] != "--" || args[2] != "-t ana" {
		t.Fatalf("notify-send: %q %q", name, args)
	}
	if strings.ContainsAny(args[3], "<>\x1b") || !strings.Contains(args[3], "&lt;b&gt;&amp;") {
		t.Fatalf("el cuerpo de notify-send no lleva marcado ni controles: %q", args[3])
	}
	if name, args := notifyCommand(notifyOSC9, "a", "b"); name != "" || args != nil {
		t.Error("OSC no ejecuta nada")
	}

	// Which method for which terminal.
	type env map[string]string
	all := func(string) bool { return true }
	no := func(string) bool { return false }
	for i, tc := range []struct {
		goos string
		env  env
		has  func(string) bool
		want notifyMethod
	}{
		{"darwin", env{"TERM_PROGRAM": "Apple_Terminal", "TERM": "xterm-256color"}, all, notifyOsascript},
		{"darwin", env{"TERM_PROGRAM": "iTerm.app", "TERM": "xterm-256color"}, all, notifyOSC9},
		{"darwin", env{"TERM_PROGRAM": "ghostty", "TERM": "xterm-ghostty"}, all, notifyOSC777},
		{"darwin", env{"TERM_PROGRAM": "WezTerm", "TERM": "xterm-256color"}, all, notifyOSC777},
		{"darwin", env{"TERM_PROGRAM": "vscode", "TERM": "xterm-256color"}, all, notifyOsascript},
		{"darwin", env{"TERM_PROGRAM": "iTerm.app", "TERM": "screen-256color", "TMUX": "/tmp/x"}, all, notifyOsascript},
		{"linux", env{"TERM": "xterm-kitty", "KITTY_WINDOW_ID": "1"}, all, notifyOSC9},
		{"linux", env{"TERM": "foot"}, all, notifyOSC777},
		{"linux", env{"TERM": "xterm-256color", "VTE_VERSION": "7600"}, all, notifyOSC777},
		{"linux", env{"TERM": "xterm-256color"}, all, notifySend},
		{"linux", env{"TERM": "xterm-256color"}, no, notifyOSC9},
		{"linux", env{"TERM": "linux"}, no, notifyNone},
		{"linux", env{"TERM": "xterm-256color", "SSH_CONNECTION": "1 2 3 4"}, all, notifyOSC9},
		{"linux", env{"TERM": "tmux-256color", "TMUX": "x", "SSH_TTY": "/dev/pts/1"}, all, notifyNone},
		{"darwin", env{"TERM_PROGRAM": "Apple_Terminal", "TERM": "xterm-256color", "SSH_TTY": "/dev/ttys1"}, all, notifyOSC9},
		{"windows", env{"TERM": "xterm-256color"}, all, notifyNone},
	} {
		if got := pickNotify(tc.goos, func(k string) string { return tc.env[k] }, tc.has); got != tc.want {
			t.Errorf("caso %d (%s %v): método %d, se esperaba %d", i, tc.goos, tc.env, got, tc.want)
		}
	}
}

// ---- 8. Images ----

// A 40x20 lossless WebP of the quadrants pattern (cwebp -lossless).
const quadrantsWebP = "UklGRjoAAABXRUJQVlA4TC4AAAAvJ8AEAB8gEEjeHzqN+RcQFPwf3fxHZA9ATcA0DCYxicmOvAiI6P8EhGYzcdgM"

// The same pattern as a lossy WebP (cwebp -q 90).
const quadrantsWebPLossy = "UklGRuYAAABXRUJQVlA4INoAAABwCACdASooABQAPi0Sh0KhoQ1SAAwBYlkLMC/APsAW4F6A/gASttwD8QP0rpQHmA/gH4AYoB/IPb/3FXeAP5n1EoNC3hgWbPf2EngAAP77a5//+cx/+T5v//I2f5xiLjEXGIuH0//+1mj9ZzIhPUwo//6ngzv5lW///5D6FF7iWUILXmjNf2XLc9LP/oYf/5f/3/1Iv+D5ocbdcH46/pYf53k6w3zzL+3Ibnfz1PJxZjo/oO7VyA9W/P6/EOR5aG7//om4LTfh2y3DJ6MwBVfcStahG8cmMwAAAA=="

func webpBytes(t *testing.T, b64 string) []byte {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func bmpBytes(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := bmp.Encode(&b, quadrants(40, 20)); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestDecodeWebPAndBMP(t *testing.T) {
	for name, data := range map[string][]byte{
		"webp sin pérdida": webpBytes(t, quadrantsWebP),
		"webp con pérdida": webpBytes(t, quadrantsWebPLossy),
		"bmp":              bmpBytes(t),
	} {
		pic, err := decodePicture(data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if pic.w != 40 || pic.h != 20 || pic.thumb.Bounds().Dx() != 40 || pic.thumb.Bounds().Dy() != 20 {
			t.Fatalf("%s: tamaño %dx%d, miniatura %v", name, pic.w, pic.h, pic.thumb.Bounds())
		}
		got := []byte{letter(pic.thumb.RGBAAt(5, 3)), letter(pic.thumb.RGBAAt(35, 3)), letter(pic.thumb.RGBAAt(5, 16)), letter(pic.thumb.RGBAAt(35, 16))}
		if string(got) != "RGBW" {
			t.Fatalf("%s: colores %s, se esperaba RGBW", name, got)
		}
	}
	// Truncated files fail cleanly.
	if _, err := decodePicture(webpBytes(t, quadrantsWebP)[:40]); err == nil {
		t.Fatal("un WebP truncado debía fallar")
	}
	if _, err := decodePicture(bmpBytes(t)[:100]); err == nil {
		t.Fatal("un BMP truncado debía fallar")
	}
	// The same size guard as the other formats, from the header alone: a BMP
	// header claiming 50000 x 50000 with no pixel data behind it.
	bomb := append([]byte(nil), bmpBytes(t)[:54]...)
	put := func(off int, v uint32) {
		bomb[off], bomb[off+1], bomb[off+2], bomb[off+3] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24)
	}
	put(18, 50000)
	put(22, 50000)
	if _, err := decodePicture(bomb); !errors.Is(err, errTooManyPixels) {
		t.Fatalf("un BMP de 2500 MP debía rechazarse por tamaño: %v", err)
	}
	// And a lossless WebP whose header says 16384 x 16384 (268 MP): width
	// and height minus one are 14 bits each after the 0x2f signature.
	huge := webpBytes(t, quadrantsWebP)
	huge[21], huge[22], huge[23], huge[24] = 0xff, 0xff, 0xff, 0x0f
	if _, err := decodePicture(huge); !errors.Is(err, errTooManyPixels) {
		t.Fatalf("un WebP de 268 MP debía rechazarse por tamaño: %v", err)
	}
}

func TestWebPAndBMPOpenThePopup(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	hs.patience = 2 * time.Second
	hs.fb.blobs = map[int64][]byte{70: webpBytes(t, quadrantsWebP), 71: bmpBytes(t)}
	hs.history(1, false, append(sampleMessages(), imageMsg(60, 70, "foto.webp"), imageMsg(61, 71, "captura.BMP"))...)
	// Same image icon as the other formats, in bubbles and in the list.
	hs.want("▣ foto.webp · 2 KB", "▣ captura.BMP · 2 KB", "ana: ▣ captura.BMP")
	for idx, name := range map[int]string{3: "foto.webp", 4: "captura.BMP"} {
		hs.clickRegion(rgFileRow, 0, idx)
		d := hs.dlg(dlgImage)
		if d.img.pic == nil || d.img.pic.w != 40 || d.img.loadErr != "" {
			t.Fatalf("%s debía abrirse en la vista previa: %+v", name, d.img)
		}
		hs.want(name+" · 2 KB · 40×20 px", "▀")
		checkFrame(t, hs.m, "vista previa de "+name)
		hs.key("esc")
	}
	if hs.fb.last("download") != "" {
		t.Fatalf("ver una imagen no la descarga: %v", hs.fb.calls)
	}
}

func TestFilesDialogOpensPreview(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	hs.patience = 2 * time.Second
	hs.fb.blobs = map[int64][]byte{70: pngBytes(quadrants(40, 20))}
	hs.history(1, false, append(sampleMessages(), imageMsg(60, 70, "foto.png"))...)
	hs.clickRegion(rgFilesBtn, 0, 0)
	files := hs.dlg(dlgFiles)
	scr := hs.want("▣ foto.png", "▤ notas.pdf", "ver la imagen, o descargar")
	t.Log("\n" + scr)
	if len(files.items) != 2 || files.items[0].id != 60 {
		t.Fatalf("archivos listados: %+v", files.items)
	}

	// An image: the preview opens over the list; nothing is downloaded.
	hs.fb.calls = nil
	hs.clickRegion(rgDlgItem, 0, 0)
	d := hs.dlg(dlgImage)
	if d.parent != files || d.img.pic == nil || !hs.fb.has("fetch 70") || hs.fb.last("download") != "" {
		t.Fatalf("una imagen se abre en la vista previa, sin descargar: %v", hs.fb.calls)
	}
	hs.want("foto.png · 2 KB · 40×20 px")
	checkFrame(t, hs.m, "vista previa desde archivos")
	// Esc goes back to the list.
	hs.key("esc")
	if hs.m.dialog != files {
		t.Fatal("cerrar la vista previa vuelve a la lista de archivos")
	}
	// By keyboard too; [guardar] of the popup still downloads.
	hs.key("enter")
	hs.dlg(dlgImage)
	hs.key("g")
	if !hs.fb.has("download 70") || hs.m.dialog != files {
		t.Fatalf("[guardar] descarga y vuelve a la lista: %v", hs.fb.calls)
	}
	hs.want("Descargado en /descargas/archivo-70")

	// Anything else keeps downloading straight away.
	hs.fb.calls = nil
	hs.key("down", "enter")
	if !hs.fb.has("download 7") || hs.m.dialog != files || hs.fb.last("fetch") != "" {
		t.Fatalf("lo que no es imagen se descarga: %v", hs.fb.calls)
	}

	// Named like an image but it is not one: it is downloaded instead, and
	// the list is still there.
	hs.fb.blobs[70] = []byte("no soy una imagen")
	hs.m.images = nil
	hs.fb.calls = nil
	hs.key("up", "enter")
	if !hs.fb.has("download 70") || hs.m.dialog != files {
		t.Fatalf("una imagen ilegible se descarga: %v", hs.fb.calls)
	}
	// The chat going away closes everything, the popup over the list too.
	hs.fb.blobs[70] = pngBytes(quadrants(40, 20))
	hs.key("enter")
	hs.dlg(dlgImage)
	hs.ev(proto.EvConv, "", proto.Conversation{ID: 9, Kind: proto.KindGroup, Name: "otro", Members: 2, Joined: true})
	hs.dlg(dlgImage)
}
