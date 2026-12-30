package ui

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/eddyv73/termchat/internal/proto"
)

var (
	red   = color.RGBA{255, 0, 0, 255}
	green = color.RGBA{0, 255, 0, 255}
	blue  = color.RGBA{0, 0, 255, 255}
	white = color.RGBA{255, 255, 255, 255}
)

// quadrants is the test pattern: red | green over blue | white.
func quadrants(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := red
			switch {
			case x >= w/2 && y < h/2:
				c = green
			case x < w/2 && y >= h/2:
				c = blue
			case x >= w/2:
				c = white
			}
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func pngBytes(img image.Image) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		panic(err)
	}
	return b.Bytes()
}

func imageMsg(id, fileID int64, name string) proto.Message {
	return proto.Message{ID: id, Conv: 1, From: 2, FromName: "ana", File: &proto.File{ID: fileID, Name: name, Size: 2048}, At: at(14, 4)}
}

// letter names the pattern colour closest to c (K: dark, e.g. background).
func letter(c color.RGBA) byte {
	switch {
	case c.R > 170 && c.G > 170 && c.B > 170:
		return 'W'
	case c.R > 170 && c.G < 90 && c.B < 90:
		return 'R'
	case c.G > 170 && c.R < 90 && c.B < 90:
		return 'G'
	case c.B > 170 && c.R < 90 && c.G < 90:
		return 'B'
	case c.R < 90 && c.G < 90 && c.B < 90:
		return 'K'
	}
	return '?'
}

func letters(img *image.RGBA) []string {
	var out []string
	for y := 0; y < img.Bounds().Dy(); y++ {
		var b strings.Builder
		for x := 0; x < img.Bounds().Dx(); x++ {
			b.WriteByte(letter(img.RGBAAt(x, y)))
		}
		out = append(out, b.String())
	}
	return out
}

func TestImageDetectionAndLabels(t *testing.T) {
	for name, want := range map[string]bool{
		"foto.png": true, "FOTO.JPG": true, "a.b.jpeg": true, "anim.gif": true,
		"x.webp": true, "X.BMP": true,
		"notas.pdf": false, "png": false, "foto.png.zip": false, "x.tiff": false, "x.svg": false, "": false,
	} {
		if isImageName(name) != want {
			t.Errorf("isImageName(%q) = %v", name, !want)
		}
	}
	hs := newMain(t, 80, 24, false)
	hs.history(1, false, append(sampleMessages(), imageMsg(60, 70, "foto.png"))...)
	scr := hs.screen()
	if !strings.Contains(scr, "▣ foto.png · 2 KB") || !strings.Contains(scr, "▤ notas.pdf · 220 KB") {
		t.Fatalf("las imágenes llevan ▣ y los demás archivos ▤\n%s", scr)
	}
	if !strings.Contains(scr, "ana: ▣ foto.png") {
		t.Fatalf("la vista previa de la lista debe marcar la imagen\n%s", scr)
	}
}

func TestDecodeFormatsAndSizeGuard(t *testing.T) {
	src := quadrants(40, 20)
	var jpg, gf bytes.Buffer
	if err := jpeg.Encode(&jpg, src, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	pal := image.NewPaletted(src.Bounds(), color.Palette{red, green, blue, white})
	for y := 0; y < 20; y++ {
		for x := 0; x < 40; x++ {
			pal.Set(x, y, src.At(x, y))
		}
	}
	second := image.NewPaletted(src.Bounds(), pal.Palette) // all red: must be ignored
	if err := gif.EncodeAll(&gf, &gif.GIF{Image: []*image.Paletted{pal, second}, Delay: []int{10, 10}}); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"png": pngBytes(src), "jpeg": jpg.Bytes(), "gif": gf.Bytes()} {
		pic, err := decodePicture(data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if pic.w != 40 || pic.h != 20 || pic.thumb.Bounds().Dx() != 40 || pic.thumb.Bounds().Dy() != 20 {
			t.Fatalf("%s: tamaño %dx%d, miniatura %v", name, pic.w, pic.h, pic.thumb.Bounds())
		}
		got := []byte{letter(pic.thumb.RGBAAt(5, 3)), letter(pic.thumb.RGBAAt(35, 3)), letter(pic.thumb.RGBAAt(5, 16)), letter(pic.thumb.RGBAAt(35, 16))}
		if string(got) != "RGBW" {
			t.Fatalf("%s: colores %s, se esperaba RGBW (solo el primer cuadro)", name, got)
		}
	}

	// Not an image at all.
	if _, err := decodePicture([]byte("esto no es una imagen")); err == nil {
		t.Fatal("bytes cualesquiera no deben decodificarse")
	}
	// A truncated one fails cleanly too.
	if _, err := decodePicture(pngBytes(src)[:60]); err == nil {
		t.Fatal("un PNG truncado debía fallar")
	}

	// A header claiming an absurd canvas is refused before decoding: patch
	// the IHDR of a real PNG to 50000 x 50000 (2500 megapixels).
	bomb := pngBytes(src)
	binary.BigEndian.PutUint32(bomb[16:], 50000)
	binary.BigEndian.PutUint32(bomb[20:], 50000)
	binary.BigEndian.PutUint32(bomb[29:], crc32.ChecksumIEEE(bomb[12:29]))
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(bomb)); err != nil || cfg.Width != 50000 {
		t.Fatalf("la cabecera de prueba no quedó válida: %v %+v", err, cfg)
	}
	if _, err := decodePicture(bomb); !errors.Is(err, errTooManyPixels) {
		t.Fatalf("una imagen de 2500 MP debía rechazarse por tamaño: %v", err)
	}
	// Just under the limit by header is not refused for its size (it then
	// fails to decode because the data is not there, which is fine).
	binary.BigEndian.PutUint32(bomb[16:], 6000)
	binary.BigEndian.PutUint32(bomb[20:], 6000)
	binary.BigEndian.PutUint32(bomb[29:], crc32.ChecksumIEEE(bomb[12:29]))
	if _, err := decodePicture(bomb); err == nil || errors.Is(err, errTooManyPixels) {
		t.Fatalf("36 MP no supera el límite: %v", err)
	}

	// Large images are kept as a bounded thumbnail with the same aspect.
	pic, err := decodePicture(pngBytes(quadrants(2000, 500)))
	if err != nil {
		t.Fatal(err)
	}
	if pic.w != 2000 || pic.h != 500 || pic.thumb.Bounds().Dx() != thumbSide || pic.thumb.Bounds().Dy() != thumbSide/4 {
		t.Fatalf("miniatura inesperada: %v", pic.thumb.Bounds())
	}
}

func TestScalingAspectAndAveraging(t *testing.T) {
	for _, c := range []struct{ w, h, maxW, maxH, wantW, wantH int }{
		{200, 20, 60, 40, 60, 6},   // wide: limited by width
		{20, 200, 60, 40, 4, 40},   // tall: limited by height
		{100, 100, 60, 40, 40, 40}, // square
		{30, 10, 60, 40, 30, 10},   // fits: never enlarged
		{5000, 1, 60, 40, 60, 1},   // extreme: at least one pixel
		{1, 5000, 60, 40, 1, 40},
		{1920, 1080, 76, 36, 64, 36},
	} {
		if w, h := fitSize(c.w, c.h, c.maxW, c.maxH); w != c.wantW || h != c.wantH {
			t.Errorf("fitSize(%d,%d en %d,%d) = %d,%d; se esperaba %d,%d", c.w, c.h, c.maxW, c.maxH, w, h, c.wantW, c.wantH)
		}
	}

	// Area averaging: a fine black/white checkerboard becomes mid grey, not
	// black or white as nearest neighbour would give.
	check := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			v := uint8(0)
			if (x+y)%2 == 0 {
				v = 255
			}
			check.SetRGBA(x, y, color.RGBA{v, v, v, 255})
		}
	}
	small := boxScale(check, 8, 8)
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			if c := small.RGBAAt(x, y); c.R < 120 || c.R > 135 || c.R != c.G || c.G != c.B {
				t.Fatalf("promedio incorrecto en %d,%d: %+v", x, y, c)
			}
		}
	}
	// The pattern survives a reduction, quadrant by quadrant.
	q := letters(boxScale(quadrants(400, 300), 8, 6))
	if strings.Join(q, "/") != "RRRRGGGG/RRRRGGGG/RRRRGGGG/BBBBWWWW/BBBBWWWW/BBBBWWWW" {
		t.Fatalf("patrón reducido: %v", q)
	}
	// Bounds that do not start at the origin (sub-images) work.
	sub := quadrants(40, 40).SubImage(image.Rect(20, 0, 40, 20)).(*image.RGBA)
	if l := letters(boxScale(sub, 2, 2)); strings.Join(l, "/") != "GG/GG" {
		t.Fatalf("subimagen: %v", l)
	}

	// Transparency is composited over the popup background.
	clear := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	for i := 0; i < 4; i++ {
		clear.SetNRGBA(i, 0, color.NRGBA{255, 0, 0, 255})
		clear.SetNRGBA(i, 1, color.NRGBA{255, 255, 255, 128})
	}
	pic, err := decodePicture(pngBytes(clear))
	if err != nil {
		t.Fatal(err)
	}
	if c := pic.thumb.RGBAAt(0, 3); c != panelRGB {
		t.Fatalf("lo transparente debe quedar del color del fondo: %+v", c)
	}
	if c := pic.thumb.RGBAAt(0, 0); c != red {
		t.Fatalf("lo opaco no cambia: %+v", c)
	}
	if c := pic.thumb.RGBAAt(0, 1); c.R < 140 || c.R > 160 || c.A != 255 {
		t.Fatalf("lo semitransparente se mezcla con el fondo: %+v", c)
	}

	// Half blocks: one row per two pixel rows, upper pixel as foreground,
	// lower as background; an odd last row sits on the popup background.
	rows := halfBlocks(quadrants(4, 3))
	if len(rows) != 2 {
		t.Fatalf("3 filas de píxeles son 2 de celdas: %d", len(rows))
	}
	for _, r := range rows {
		if ansi.StringWidth(r) != 4 || strings.Trim(ansi.Strip(r), "▀") != "" {
			t.Fatalf("fila de medios bloques inesperada: %q", r)
		}
	}
	if !strings.Contains(rows[0], "38;2;255;0;0") || !strings.Contains(rows[0], "48;2;0;0;255") {
		t.Fatalf("arriba rojo sobre azul: %q", rows[0])
	}
	if !strings.Contains(rows[1], "48;2;44;44;46") {
		t.Fatalf("la última fila impar va sobre el fondo del panel: %q", rows[1])
	}
}

func TestImagePopup(t *testing.T) {
	hs := newMain(t, 80, 24, false)
	hs.fb.blobs = map[int64][]byte{70: pngBytes(quadrants(32, 32)), 72: []byte("no soy una imagen")}
	hs.history(1, false, append(sampleMessages(),
		imageMsg(60, 70, "foto.png"), imageMsg(61, 72, "rota.jpg"), imageMsg(62, 73, "perdida.gif"))...)
	fetches := func() int { return strings.Count(strings.Join(hs.fb.calls, "\n"), "fetch 70") }

	// The loading state, before the bytes arrive.
	hs.m.viewImage(hs.m.cur().msgs[3])
	if d := hs.m.dialog; d == nil || d.kind != dlgImage || !strings.Contains(hs.screen(), "cargando imagen…") {
		t.Fatalf("debía verse el estado de carga\n%s", hs.screen())
	}
	checkFrame(t, hs.m, "imagen cargando")
	hs.key("esc")

	// Click on the image row: the popup opens with the picture.
	hs.clickRegion(rgFileRow, 0, 3)
	d := hs.m.dialog
	if d == nil || d.kind != dlgImage || d.img.pic == nil || fetches() != 1 || hs.fb.has("download 70") {
		t.Fatalf("el clic en una imagen debía abrir la vista previa sin descargar: %v", hs.fb.calls)
	}
	scr := hs.screen()
	t.Log("\n" + scr)
	for _, want := range []string{"foto.png · 2 KB · 32×32 px", "[ guardar · g ]", "[ cerrar · esc ]", strings.Repeat("▀", 32)} {
		if !strings.Contains(scr, want) {
			t.Fatalf("falta %q en la vista previa\n%s", want, scr)
		}
	}
	if n := strings.Count(scr, strings.Repeat("▀", 32)); n != 16 {
		t.Fatalf("32x32 píxeles son 32 columnas por 16 filas: %d filas", n)
	}
	// What the cells show, as letters (two pixel rows per text row).
	dr := hs.m.imgDraw
	grid := letters(boxScale(d.img.pic.thumb, dr.pw, dr.ph))
	t.Log("colores por píxel (R rojo, G verde, B azul, W blanco):\n" + strings.Join(grid, "\n"))
	if grid[0] != strings.Repeat("R", 16)+strings.Repeat("G", 16) || grid[31] != strings.Repeat("B", 16)+strings.Repeat("W", 16) {
		t.Fatalf("el patrón no se dibujó bien:\n%s", strings.Join(grid, "\n"))
	}
	raw := strings.Join(hs.m.render(), "\n")
	if !strings.Contains(raw, "38;2;255;0;0") || !strings.Contains(raw, "38;2;0;0;255") {
		t.Fatal("faltan los colores del patrón en la salida")
	}
	checkFrame(t, hs.m, "imagen")

	// Esc closes; reopening uses the cache.
	hs.key("esc")
	if hs.m.dialog != nil {
		t.Fatal("Esc debía cerrar la vista previa")
	}
	// Enter on the selected image opens it (keyboard only).
	hs.key("shift+tab") // the clicked image is still the selected message
	if hs.m.cur().sel != 3 {
		t.Fatalf("selección: %d", hs.m.cur().sel)
	}
	hs.key("enter")
	if hs.m.dialog == nil || hs.m.dialog.kind != dlgImage || hs.m.dialog.img.pic == nil || fetches() != 1 {
		t.Fatalf("Enter debía abrir la vista previa desde la caché: %d descargas", fetches())
	}
	// A click outside closes.
	hs.click(0, 0)
	if hs.m.dialog != nil {
		t.Fatal("el clic fuera debía cerrar la vista previa")
	}

	// Resizing re-renders to fit, keeping the aspect ratio.
	hs.key("enter")
	hs.send(tea.WindowSizeMsg{Width: 30, Height: 12})
	checkFrame(t, hs.m, "imagen 30x12")
	if dr := hs.m.imgDraw; dr.pw != 16 || dr.ph != 16 {
		t.Fatalf("en 30x12 caben 8 filas, 16x16 píxeles: %dx%d", dr.pw, dr.ph)
	}
	hs.send(tea.WindowSizeMsg{Width: 22, Height: 8})
	checkFrame(t, hs.m, "imagen 22x8")
	hs.send(tea.WindowSizeMsg{Width: 20, Height: 8})
	hs.send(tea.WindowSizeMsg{Width: 26, Height: 5})
	checkFrame(t, hs.m, "imagen 26x5")
	hs.send(tea.WindowSizeMsg{Width: 80, Height: 24})
	if dr := hs.m.imgDraw; dr.pw != 32 || dr.ph != 32 {
		t.Fatalf("al volver a 80x24 debe verse completa: %dx%d", dr.pw, dr.ph)
	}

	// [guardar] downloads and closes; so does the g key.
	hs.clickButton("guardar · g")
	if !hs.fb.has("download 70") || hs.m.dialog != nil {
		t.Fatalf("[guardar] debía descargar: %v", hs.fb.calls)
	}
	hs.fb.calls = nil
	hs.key("enter", "g")
	if !hs.fb.has("download 70") || hs.m.dialog != nil || hs.fb.has("fetch 70") {
		t.Fatalf("g debía descargar: %v", hs.fb.calls)
	}
	// Buttons by keyboard: [cerrar] is the default, ← goes to [guardar].
	hs.fb.calls = nil
	hs.key("enter", "enter")
	if hs.m.dialog != nil || hs.fb.has("download 70") {
		t.Fatal("Enter en la vista previa cierra (botón por defecto)")
	}
	hs.key("enter", "left", "enter")
	if !hs.fb.has("download 70") {
		t.Fatal("← Enter debía guardar")
	}

	// Context menu of an image: view and download.
	hs.key("esc")
	r := hs.region(rgFileRow, 0, 3)
	hs.rightClick(r.x+1, r.y)
	labels := hs.menuLabels()
	if !contains(labels, "Ver imagen") || !contains(labels, "Descargar") {
		t.Fatalf("menú de imagen: %v", labels)
	}
	hs.clickMenu("Ver imagen")
	if hs.m.dialog == nil || hs.m.dialog.kind != dlgImage {
		t.Fatal("'Ver imagen' debía abrir la vista previa")
	}
	hs.key("esc")

	// A non-image file still downloads straight away, with no "Ver imagen".
	hs.fb.calls = nil
	hs.clickRegion(rgFileRow, 0, 2)
	if !hs.fb.has("download 7") || hs.m.dialog != nil || hs.fb.last("fetch") != "" {
		t.Fatalf("un PDF se descarga directamente: %v", hs.fb.calls)
	}
	r = hs.region(rgFileRow, 0, 2)
	hs.rightClick(r.x+1, r.y)
	if contains(hs.menuLabels(), "Ver imagen") {
		t.Fatal("un PDF no tiene 'Ver imagen'")
	}
	hs.key("esc")

	// Named like an image but not decodable: notice + plain download.
	hs.fb.calls = nil
	hs.clickRegion(rgFileRow, 0, 4)
	if hs.m.dialog != nil || !hs.fb.has("fetch 72") || !hs.fb.has("download 72") {
		t.Fatalf("una imagen rota debía descargarse como archivo: %v", hs.fb.calls)
	}
	// Network failure: clean error state inside the popup, nothing downloaded.
	hs.fb.calls = nil
	hs.fb.fetchErr = errors.New("sin conexión con el servidor")
	hs.clickRegion(rgFileRow, 0, 5)
	if hs.m.dialog == nil || !strings.Contains(hs.screen(), "No se pudo cargar la imagen: sin conexión") || hs.fb.last("download") != "" {
		t.Fatalf("un fallo de red debe verse en la vista previa\n%s", hs.screen())
	}
	checkFrame(t, hs.m, "imagen con error")
	hs.key("esc")
	hs.fb.fetchErr = nil

	// The cache is bounded.
	for i := int64(0); i < imageCacheSize+4; i++ {
		hs.fb.blobs[200+i] = pngBytes(quadrants(4, 4))
		hs.run(hs.m.viewImage(imageMsg(300+i, 200+i, "x.png")))
	}
	if len(hs.m.images) != imageCacheSize || hs.m.cachedPicture(70) != nil || hs.m.cachedPicture(200+imageCacheSize+3) == nil {
		t.Fatalf("la caché debe conservar solo las últimas %d: %d", imageCacheSize, len(hs.m.images))
	}
}

func TestImagePopupShapes(t *testing.T) {
	hs := newMain(t, 100, 30, false)
	hs.fb.blobs = map[int64][]byte{
		80: pngBytes(quadrants(1200, 100)), // very wide
		81: pngBytes(quadrants(100, 1200)), // very tall
	}
	cols, rows := 100-2-4, 30-4-2 // what the popup leaves for the picture
	hs.patience = 5 * time.Second // decoding 1200 px is slow under -race

	hs.run(hs.m.viewImage(imageMsg(90, 80, "ancha.png")))
	dr := hs.m.imgDraw
	hs.m.View()
	dr = hs.m.imgDraw
	if dr.pw != cols || dr.ph != 8 || len(dr.lines) != 4 {
		t.Fatalf("imagen ancha: %dx%d px en %d filas (caben %d columnas)", dr.pw, dr.ph, len(dr.lines), cols)
	}
	checkFrame(t, hs.m, "imagen ancha")
	t.Log("\n" + hs.screen())

	hs.run(hs.m.viewImage(imageMsg(91, 81, "alta.png")))
	hs.m.View()
	dr = hs.m.imgDraw
	if dr.ph != rows*2 || dr.pw != 4 || len(dr.lines) != rows {
		t.Fatalf("imagen alta: %dx%d px en %d filas (caben %d)", dr.pw, dr.ph, len(dr.lines), rows)
	}
	checkFrame(t, hs.m, "imagen alta")
	// The popup stays inside the window and its buttons are reachable.
	box := hs.region(rgDialog, 0, 0)
	if box.y < 0 || box.y+box.h > 30 {
		t.Fatalf("la vista previa se sale de la ventana: %+v", box)
	}
	hs.clickButton("cerrar · esc")
	if hs.m.dialog != nil {
		t.Fatal("[cerrar] debía cerrar")
	}
}
