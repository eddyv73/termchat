package ui

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif" // first frame only
	_ "image/jpeg"
	_ "image/png"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/webp" // still images; of an animation, nothing

	"github.com/eddyv73/termchat/internal/client"
	"github.com/eddyv73/termchat/internal/proto"
)

const (
	// maxImagePixels is the largest image decoded: the file comes from
	// another user, and width x height is what costs memory, not its bytes.
	maxImagePixels = 40_000_000
	// thumbSide bounds the copy kept in memory; no terminal shows more.
	thumbSide = 640
	// imageCacheSize is how many decoded previews are kept per session.
	imageCacheSize = 6
)

// panelRGB is cPanel, the popup background transparent pixels sit on.
var panelRGB = color.RGBA{0x2C, 0x2C, 0x2E, 0xFF}

// isImageName reports whether a file name has a previewable extension.
func isImageName(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp":
		return true
	}
	return false
}

// fileMark is the symbol in front of an attachment: ▣ for images that can
// be previewed, ▤ for everything else.
func fileMark(name string) string {
	if isImageName(name) {
		return "▣"
	}
	return "▤"
}

// picture is a decoded image, already flattened over the popup background
// and reduced to at most thumbSide per side.
type picture struct {
	fileID int64
	w, h   int // original pixel size
	thumb  *image.RGBA
}

// errTooManyPixels is returned for images over maxImagePixels.
var errTooManyPixels = errors.New("la imagen tiene demasiados píxeles para mostrarla")

// decodePicture checks the header first (so a huge canvas is refused before
// anything is allocated), then decodes and reduces the image.
func decodePicture(data []byte) (*picture, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("no es una imagen válida: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, errors.New("la imagen no tiene tamaño")
	}
	if int64(cfg.Width)*int64(cfg.Height) > maxImagePixels {
		return nil, errTooManyPixels
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("no se pudo leer la imagen: %w", err)
	}
	b := img.Bounds()
	tw, th := fitSize(b.Dx(), b.Dy(), thumbSide, thumbSide)
	return &picture{w: b.Dx(), h: b.Dy(), thumb: boxScale(img, tw, th)}, nil
}

// fitSize scales w x h down to fit inside maxW x maxH keeping the aspect
// ratio. It never enlarges and never returns less than 1 per side.
func fitSize(w, h, maxW, maxH int) (int, int) {
	if w <= 0 || h <= 0 || maxW <= 0 || maxH <= 0 {
		return 1, 1
	}
	if w <= maxW && h <= maxH {
		return w, h
	}
	// Compare w/maxW with h/maxH without floats.
	if int64(w)*int64(maxH) >= int64(h)*int64(maxW) {
		return maxW, max(int((int64(h)*int64(maxW)+int64(w)/2)/int64(w)), 1)
	}
	return max(int((int64(w)*int64(maxH)+int64(h)/2)/int64(h)), 1), maxH
}

// boxScale reduces src to tw x th by area averaging: every source pixel
// contributes to the destination cell it falls in. Transparency is
// composited over the popup background. The source is read in bands, so a
// large image never needs a full-size RGBA copy.
func boxScale(src image.Image, tw, th int) *image.RGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	tw, th = min(max(tw, 1), sw), min(max(th, 1), sh)
	sum := make([]uint32, tw*th*3)
	cnt := make([]uint32, tw*th)
	xmap := make([]int, sw)
	for x := range xmap {
		xmap[x] = x * tw / sw
	}
	const bandH = 64
	band := image.NewRGBA(image.Rect(0, 0, sw, min(bandH, sh)))
	bg := image.NewUniform(panelRGB)
	for y0 := 0; y0 < sh; y0 += bandH {
		rows := min(bandH, sh-y0)
		r := image.Rect(0, 0, sw, rows)
		draw.Draw(band, r, bg, image.Point{}, draw.Src)
		draw.Draw(band, r, src, image.Pt(sb.Min.X, sb.Min.Y+y0), draw.Over)
		for y := 0; y < rows; y++ {
			ty := (y0 + y) * th / sh
			line := band.Pix[y*band.Stride : y*band.Stride+sw*4]
			for x := 0; x < sw; x++ {
				i := ty*tw + xmap[x]
				sum[i*3] += uint32(line[x*4])
				sum[i*3+1] += uint32(line[x*4+1])
				sum[i*3+2] += uint32(line[x*4+2])
				cnt[i]++
			}
		}
	}
	out := image.NewRGBA(image.Rect(0, 0, tw, th))
	for i, n := range cnt {
		if n == 0 {
			n = 1
		}
		out.Pix[i*4] = uint8((sum[i*3] + n/2) / n)
		out.Pix[i*4+1] = uint8((sum[i*3+1] + n/2) / n)
		out.Pix[i*4+2] = uint8((sum[i*3+2] + n/2) / n)
		out.Pix[i*4+3] = 0xFF
	}
	return out
}

// halfBlocks draws img as rows of ▀: the foreground is the upper pixel of
// each cell and the background the lower one, so a cell holds two pixels.
// An odd last row shows the popup background below. Colours go through
// lipgloss so the terminal's colour profile is respected.
func halfBlocks(img *image.RGBA) []string {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	at := func(x, y int) color.RGBA {
		if y >= h {
			return panelRGB
		}
		i := y*img.Stride + x*4
		return color.RGBA{img.Pix[i], img.Pix[i+1], img.Pix[i+2], 0xFF}
	}
	lines := make([]string, 0, (h+1)/2)
	for y := 0; y < h; y += 2 {
		var b strings.Builder
		// Runs of identical cells share one style.
		for x := 0; x < w; {
			top, bot := at(x, y), at(x, y+1)
			n := 1
			for x+n < w && at(x+n, y) == top && at(x+n, y+1) == bot {
				n++
			}
			b.WriteString(lipgloss.NewStyle().Foreground(top).Background(bot).Render(strings.Repeat("▀", n)))
			x += n
		}
		lines = append(lines, b.String())
	}
	return lines
}

// imageView is the state of the preview popup.
type imageView struct {
	msg     proto.Message
	pic     *picture // nil while loading
	loadErr string
}

// imageDrawing caches the half-block rows for one popup size.
type imageDrawing struct {
	fileID     int64
	cols, rows int
	lines      []string
	pw, ph     int
}

func (m *Model) cachedPicture(fileID int64) *picture {
	for i, p := range m.images {
		if p.fileID == fileID {
			// Most recently used goes last.
			m.images = append(append(m.images[:i:i], m.images[i+1:]...), p)
			return p
		}
	}
	return nil
}

func (m *Model) cachePicture(p *picture) {
	if m.cachedPicture(p.fileID) != nil {
		return
	}
	m.images = append(m.images, p)
	if len(m.images) > imageCacheSize {
		m.images = m.images[len(m.images)-imageCacheSize:]
	}
}

// openFile is what a click or Enter on a file message does: images open the
// preview, anything else downloads.
func (m *Model) openFile(msg proto.Message) tea.Cmd {
	if msg.File != nil && isImageName(msg.File.Name) {
		return m.viewImage(msg)
	}
	return m.download(msg)
}

// openFileFrom is openFile for a dialog that lists files: the preview popup
// opens over it and closing the popup returns to the list.
func (m *Model) openFileFrom(msg proto.Message) tea.Cmd {
	list := m.dialog
	cmd := m.openFile(msg)
	if m.dialog != nil && m.dialog != list && m.dialog.kind == dlgImage {
		m.dialog.parent = list
	}
	return cmd
}

// viewImage opens the preview popup, loading the image when it is not cached.
func (m *Model) viewImage(msg proto.Message) tea.Cmd {
	if msg.File == nil || m.backend == nil {
		return nil
	}
	v := &imageView{msg: msg, pic: m.cachedPicture(msg.File.ID)}
	save := func(m *Model) tea.Cmd {
		return tea.Batch(closeDialog(m), m.download(msg))
	}
	d := &dialog{kind: dlgImage, conv: msg.Conv, img: v,
		title: m.imageTitle(v),
		buttons: []dlgButton{
			{label: "guardar · g", act: save},
			{label: "cerrar · esc", act: closeDialog},
		},
		hotkeys: map[string]func(m *Model) tea.Cmd{"g": save, "s": save, "q": closeDialog},
	}
	m.dialog = d.start()
	d.btn = 1
	if v.pic != nil {
		return nil
	}
	b, gen := m.backend, m.gen
	return func() tea.Msg {
		res := imageLoadedMsg{gen: gen, msg: msg}
		data, err := b.Fetch(msg.File.ID)
		if err != nil {
			res.err = err
			return res
		}
		pic, err := decodePicture(data)
		if err != nil {
			res.err, res.broken = err, true
			return res
		}
		pic.fileID = msg.File.ID
		res.pic = pic
		return res
	}
}

func (m *Model) imageTitle(v *imageView) string {
	f := v.msg.File
	title := clean(f.Name, false) + " · " + client.HumanSize(f.Size)
	if v.pic != nil {
		title += fmt.Sprintf(" · %d×%d px", v.pic.w, v.pic.h)
	}
	return title
}

func (m *Model) onImageLoaded(msg imageLoadedMsg) tea.Cmd {
	if msg.pic != nil {
		m.cachePicture(msg.pic)
	}
	d := m.dialog
	open := d != nil && d.img != nil && d.img.msg.File.ID == msg.msg.File.ID
	switch {
	case msg.broken:
		// Named like an image but it is not one we can show: behave as with
		// any other file.
		name := clean(msg.msg.File.Name, false)
		if !open {
			m.warn("No se pudo mostrar " + name + ": " + msg.err.Error())
			return nil
		}
		m.dialog = d.parent
		cmd := m.download(msg.msg)
		m.warn("No se pudo mostrar " + name + " (" + msg.err.Error() + "); se descarga.")
		return cmd
	case !open:
		return nil
	case msg.err != nil:
		d.img.loadErr = msg.err.Error()
	default:
		d.img.pic = msg.pic
		d.title = m.imageTitle(d.img)
	}
	return nil
}

// imageRows lays the preview popup out for the current window: it returns
// the dialog width and its content rows (each exactly width-4 cells, on the
// panel background).
func (m *Model) imageRows(d *dialog, maxW int) (int, []string) {
	v := d.img
	// Rows left for the picture: borders, the blank line and the buttons
	// take four; a margin is kept when the window is tall enough.
	cols, rows := maxW-4, m.h-4
	if m.h >= 14 {
		rows -= 2
	}
	note := func(text string, st lipgloss.Style) (int, []string) {
		dw := min(maxW, max(46, min(width(d.title)+6, maxW)))
		iw := dw - 4
		var out []string
		for _, l := range wrap(text, iw) {
			out = append(out, stPanel.Render(spaces((iw-width(l))/2))+st.Render(fit(l, iw-(iw-width(l))/2)))
		}
		return dw, out
	}
	switch {
	case v.loadErr != "":
		return note("No se pudo cargar la imagen: "+v.loadErr, stPanel.Foreground(cAmber))
	case v.pic == nil:
		return note("cargando imagen…", stPanelDim)
	case cols < 8 || rows < 2:
		return note("No hay espacio para mostrar la imagen. Agranda la ventana.", stPanelDim)
	}
	dr := &m.imgDraw
	if dr.fileID != v.pic.fileID || dr.cols != cols || dr.rows != rows || dr.lines == nil {
		// One cell is two pixels tall and about twice as tall as wide, so
		// pixels are square: the box is cols x 2*rows pixels.
		pw, ph := fitSize(v.pic.w, v.pic.h, cols, rows*2)
		small := boxScale(v.pic.thumb, pw, ph)
		pw, ph = small.Bounds().Dx(), small.Bounds().Dy()
		*dr = imageDrawing{fileID: v.pic.fileID, cols: cols, rows: rows, lines: halfBlocks(small), pw: pw, ph: ph}
	}
	dw := min(maxW, max(dr.pw+4, 46, min(width(d.title)+6, maxW)))
	iw := dw - 4
	left := (iw - dr.pw) / 2
	out := make([]string, 0, len(dr.lines))
	for _, l := range dr.lines {
		out = append(out, stPanel.Render(spaces(left))+l+stPanel.Render(spaces(iw-left-dr.pw)))
	}
	return dw, out
}
