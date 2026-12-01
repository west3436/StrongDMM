package mcpserver

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"sort"
	"strconv"

	"sdmm/internal/app/render/bucket/level/chunk/unit"
	"sdmm/internal/dmapi/dmicon"
	"sdmm/internal/dmapi/dmmap"
	"sdmm/internal/dmapi/dmmap/dmmdata/dmmprefab"
	"sdmm/internal/util"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

// renderOpts configures the software renderer.
type renderOpts struct {
	Region  Region
	Scale   float64 // output pixels per world pixel; 0 = fit into MaxSize
	MaxSize int     // max width/height of the output when Scale is 0

	Types          map[string]bool // base types to draw
	Include        []string        // when not empty, draw only these types (and subtypes)
	Exclude        []string        // never draw these types (and subtypes)
	MinLayer       *float64
	MaxLayer       *float64
	Planes         map[float64]bool
	Filter         func(p *dmmprefab.Prefab) bool // extra filter
	Grid           bool
	Labels         bool
	AreaOverlay    bool
	HighlightPaths []string
	HighlightTiles map[util.Point]bool
	HighlightColor color.RGBA
	Title          string
}

type renderResult struct {
	Image       *image.RGBA
	Scale       float64
	TilePx      float64
	Sprites     int
	Missing     map[string]int // "icon:state" -> count of instances drawn with a placeholder
	AreaLegend  []areaLegendEntry
	Highlighted int
}

type areaLegendEntry struct {
	Area  string `json:"area"`
	Color string `json:"color"`
	Tiles int    `json:"tiles"`
}

var (
	colBackground = color.RGBA{24, 24, 28, 255}
	colVoid       = color.RGBA{0, 0, 0, 255}
	colGrid       = color.RGBA{255, 255, 255, 40}
	colGridMajor  = color.RGBA{255, 255, 255, 90}
	colText       = color.RGBA{230, 230, 230, 255}
	colHighlight  = color.RGBA{255, 0, 200, 255}
	colAreaBorder = color.RGBA{255, 255, 255, 200}
)

var areaPalette = []color.RGBA{
	{230, 25, 75, 255}, {60, 180, 75, 255}, {255, 225, 25, 255}, {0, 130, 200, 255},
	{245, 130, 48, 255}, {145, 30, 180, 255}, {70, 240, 240, 255}, {240, 50, 230, 255},
	{210, 245, 60, 255}, {250, 190, 212, 255}, {0, 128, 128, 255}, {220, 190, 255, 255},
	{170, 110, 40, 255}, {255, 250, 200, 255}, {128, 0, 0, 255}, {170, 255, 195, 255},
	{128, 128, 0, 255}, {255, 215, 180, 255}, {0, 0, 128, 255}, {128, 128, 128, 255},
}

type drawUnit struct {
	u       unit.Unit
	x, y    int
	missing string
}

func (o *renderOpts) accepts(p *dmmprefab.Prefab) bool {
	path := p.Path()
	if o.Types != nil && !o.Types[baseType(path)] {
		return false
	}
	if len(o.Include) > 0 {
		ok := false
		for _, inc := range o.Include {
			if isSubtype(path, inc) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	for _, exc := range o.Exclude {
		if isSubtype(path, exc) {
			return false
		}
	}
	if o.MinLayer != nil || o.MaxLayer != nil {
		layer := float64(p.Vars().FloatV("layer", 0))
		if o.MinLayer != nil && layer < *o.MinLayer {
			return false
		}
		if o.MaxLayer != nil && layer > *o.MaxLayer {
			return false
		}
	}
	if o.Planes != nil {
		if !o.Planes[float64(p.Vars().FloatV("plane", 0))] {
			return false
		}
	}
	if o.Filter != nil && !o.Filter(p) {
		return false
	}
	return true
}

// spriteStatus resolves whether the instance has a real sprite. Returns an empty string if it has one.
func spriteStatus(p *dmmprefab.Prefab) string {
	icon, _ := p.Vars().Text("icon")
	state, _ := p.Vars().Text("icon_state")
	if icon == "" {
		return ""
	}
	dmi, err := dmicon.Cache.Get(icon)
	if err != nil || dmi == nil {
		return icon
	}
	if _, err := dmi.State(state); err != nil {
		return icon + ":" + state
	}
	return ""
}

func renderMap(dmm *dmmap.Dmm, o renderOpts) *renderResult {
	r := o.Region
	iconSize := dmmap.WorldIconSize
	if iconSize <= 0 {
		iconSize = 32
	}
	worldW := float64(r.Width() * iconSize)
	worldH := float64(r.Height() * iconSize)

	scale := o.Scale
	if scale <= 0 {
		maxSize := o.MaxSize
		if maxSize <= 0 {
			maxSize = 1536
		}
		scale = math.Min(float64(maxSize)/math.Max(worldW, worldH), 4)
		if scale >= 1 {
			scale = math.Floor(scale)
		}
	}
	tilePx := float64(iconSize) * scale

	// Margins for coordinate labels.
	leftMargin, bottomMargin, topMargin := 0, 0, 0
	if o.Labels {
		leftMargin = 7*len(strconv.Itoa(r.Y2)) + 6
		bottomMargin = 16
	}
	if o.Title != "" {
		topMargin = 16
	}
	contentW := int(math.Ceil(worldW * scale))
	contentH := int(math.Ceil(worldH * scale))
	img := image.NewRGBA(image.Rect(0, 0, contentW+leftMargin, contentH+bottomMargin+topMargin))
	fillRect(img, img.Bounds(), colBackground)
	content := image.Rect(leftMargin, topMargin, leftMargin+contentW, topMargin+contentH)
	fillRect(img, content, colVoid)

	res := &renderResult{Image: img, Scale: scale, TilePx: tilePx, Missing: map[string]int{}}

	// Collect units around the region (sprites can overlap it from neighbours).
	const margin = 2
	var units []drawUnit
	for y := min(r.Y2+margin, dmm.MaxY); y >= max(r.Y1-margin, 1); y-- {
		for x := max(r.X1-margin, 1); x <= min(r.X2+margin, dmm.MaxX); x++ {
			tile := dmm.GetTile(util.Point{X: x, Y: y, Z: r.Z})
			for _, inst := range tile.Instances() {
				if !o.accepts(inst.Prefab()) {
					continue
				}
				u := unit.Make(x, y, inst, iconSize)
				units = append(units, drawUnit{u: u, x: x, y: y, missing: spriteStatus(inst.Prefab())})
			}
		}
	}
	// Same ordering idea as the editor: by layer, then north to south, west to east, then instance order.
	sort.SliceStable(units, func(i, j int) bool { return units[i].u.Layer() < units[j].u.Layer() })

	wx0 := float64((r.X1 - 1) * iconSize)
	wyTop := float64(r.Y2 * iconSize)
	for _, du := range units {
		u := du.u
		sp := u.Sprite()
		if du.missing != "" && r.Contains(util.Point{X: du.x, Y: du.y, Z: r.Z}) {
			res.Missing[du.missing]++
		}
		src, ok := sp.Image().(*image.NRGBA)
		if !ok {
			continue
		}
		b := u.ViewBounds()
		dx := float64(content.Min.X) + (float64(b.X1)-wx0)*scale
		dy := float64(content.Min.Y) + (wyTop-float64(b.Y2))*scale
		blendSprite(img, content, src, image.Rect(sp.X1, sp.Y1, sp.X2, sp.Y2), dx, dy, scale,
			float64(u.R()), float64(u.G()), float64(u.B()), float64(u.A()))
		res.Sprites++
	}

	tileRect := func(x, y int) image.Rectangle {
		x0 := content.Min.X + int(math.Round(float64(x-r.X1)*tilePx))
		y0 := content.Min.Y + int(math.Round(float64(r.Y2-y)*tilePx))
		x1 := content.Min.X + int(math.Round(float64(x-r.X1+1)*tilePx))
		y1 := content.Min.Y + int(math.Round(float64(r.Y2-y+1)*tilePx))
		return image.Rect(x0, y0, x1, y1)
	}

	if o.AreaOverlay {
		res.AreaLegend = drawAreaOverlay(img, dmm, r, tileRect)
	}

	step := labelStep(tilePx)
	if o.Grid {
		for x := r.X1; x <= r.X2+1; x++ {
			c := colGrid
			if (x-1)%step == 0 {
				c = colGridMajor
			} else if tilePx < 6 {
				continue
			}
			px := content.Min.X + int(math.Round(float64(x-r.X1)*tilePx))
			fillRect(img, image.Rect(px, content.Min.Y, px+1, content.Max.Y), c)
		}
		for y := r.Y1; y <= r.Y2+1; y++ {
			c := colGrid
			if (y-1)%step == 0 {
				c = colGridMajor
			} else if tilePx < 6 {
				continue
			}
			py := content.Min.Y + int(math.Round(float64(r.Y2+1-y)*tilePx))
			fillRect(img, image.Rect(content.Min.X, py, content.Max.X, py+1), c)
		}
	}

	hlColor := o.HighlightColor
	if hlColor.A == 0 {
		hlColor = colHighlight
	}
	if len(o.HighlightPaths) > 0 || len(o.HighlightTiles) > 0 {
		for y := r.Y1; y <= r.Y2; y++ {
			for x := r.X1; x <= r.X2; x++ {
				p := util.Point{X: x, Y: y, Z: r.Z}
				hit := o.HighlightTiles[p]
				if !hit && len(o.HighlightPaths) > 0 {
					for _, inst := range dmm.GetTile(p).Instances() {
						for _, hp := range o.HighlightPaths {
							if isSubtype(inst.Prefab().Path(), hp) {
								hit = true
							}
						}
					}
				}
				if hit {
					res.Highlighted++
					strokeRect(img, tileRect(x, y), hlColor, max(1, int(tilePx/12)))
				}
			}
		}
	}

	if o.Labels {
		for x := r.X1; x <= r.X2; x++ {
			if x%step != 0 && (x != r.X1 || float64(step-x%step)*tilePx < 24) {
				continue
			}
			tr := tileRect(x, r.Y1)
			label := strconv.Itoa(x)
			lx := (tr.Min.X+tr.Max.X)/2 - 7*len(label)/2
			if lx+7*len(label) > img.Bounds().Max.X {
				lx = img.Bounds().Max.X - 7*len(label)
			}
			drawText(img, max(lx, content.Min.X), content.Max.Y+13, label, colText)
		}
		for y := r.Y1; y <= r.Y2; y++ {
			if y%step != 0 && (y != r.Y1 || float64(step-y%step)*tilePx < 14) {
				continue
			}
			tr := tileRect(r.X1, y)
			label := strconv.Itoa(y)
			ly := (tr.Min.Y+tr.Max.Y)/2 + 5
			drawText(img, leftMargin-4-7*len(label), min(max(ly, content.Min.Y+10), content.Max.Y), label, colText)
		}
	}
	if o.Title != "" {
		drawText(img, 3, 12, o.Title, colText)
	}
	return res
}

func labelStep(tilePx float64) int {
	for _, s := range []int{1, 2, 5, 10, 20, 25, 50, 100} {
		if float64(s)*tilePx >= 28 {
			return s
		}
	}
	return 100
}

func drawAreaOverlay(img *image.RGBA, dmm *dmmap.Dmm, r Region, tileRect func(x, y int) image.Rectangle) []areaLegendEntry {
	areaOf := func(x, y int) string {
		for _, i := range dmm.GetTile(util.Point{X: x, Y: y, Z: r.Z}).Instances() {
			if baseType(i.Prefab().Path()) == "area" {
				return i.Prefab().Path()
			}
		}
		return ""
	}
	index := map[string]int{}
	var legend []areaLegendEntry
	for y := r.Y2; y >= r.Y1; y-- {
		for x := r.X1; x <= r.X2; x++ {
			a := areaOf(x, y)
			idx, ok := index[a]
			if !ok {
				idx = len(legend)
				index[a] = idx
				c := areaPalette[idx%len(areaPalette)]
				legend = append(legend, areaLegendEntry{Area: a, Color: fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)})
			}
			legend[idx].Tiles++
			c := areaPalette[idx%len(areaPalette)]
			c.A = 110
			blendRect(img, tileRect(x, y), c)
		}
	}
	// Area borders.
	for y := r.Y2; y >= r.Y1; y-- {
		for x := r.X1; x <= r.X2; x++ {
			a := areaOf(x, y)
			tr := tileRect(x, y)
			if x < r.X2 && areaOf(x+1, y) != a {
				fillRect(img, image.Rect(tr.Max.X-1, tr.Min.Y, tr.Max.X+1, tr.Max.Y), colAreaBorder)
			}
			if y > r.Y1 && areaOf(x, y-1) != a {
				fillRect(img, image.Rect(tr.Min.X, tr.Max.Y-1, tr.Max.X, tr.Max.Y+1), colAreaBorder)
			}
		}
	}
	return legend
}

// blendSprite draws a tinted, scaled (nearest neighbour) sprite region onto dst with alpha blending.
func blendSprite(dst *image.RGBA, clip image.Rectangle, src *image.NRGBA, sr image.Rectangle, dx, dy, scale, tr, tg, tb, ta float64) {
	w := float64(sr.Dx()) * scale
	h := float64(sr.Dy()) * scale
	x0 := max(int(math.Floor(dx)), clip.Min.X)
	x1 := min(int(math.Ceil(dx+w)), clip.Max.X)
	y0 := max(int(math.Floor(dy)), clip.Min.Y)
	y1 := min(int(math.Ceil(dy+h)), clip.Max.Y)
	sb := src.Bounds()
	for py := y0; py < y1; py++ {
		sy := sr.Min.Y + int(math.Floor((float64(py)+0.5-dy)/scale))
		if sy < sr.Min.Y || sy >= sr.Max.Y || sy < sb.Min.Y || sy >= sb.Max.Y {
			continue
		}
		for px := x0; px < x1; px++ {
			sx := sr.Min.X + int(math.Floor((float64(px)+0.5-dx)/scale))
			if sx < sr.Min.X || sx >= sr.Max.X || sx < sb.Min.X || sx >= sb.Max.X {
				continue
			}
			si := src.PixOffset(sx, sy)
			a := float64(src.Pix[si+3]) / 255 * ta
			if a <= 0 {
				continue
			}
			di := dst.PixOffset(px, py)
			inv := 1 - a
			dst.Pix[di] = clamp8(float64(src.Pix[si])*tr*a + float64(dst.Pix[di])*inv)
			dst.Pix[di+1] = clamp8(float64(src.Pix[si+1])*tg*a + float64(dst.Pix[di+1])*inv)
			dst.Pix[di+2] = clamp8(float64(src.Pix[si+2])*tb*a + float64(dst.Pix[di+2])*inv)
			dst.Pix[di+3] = clamp8(255*a + float64(dst.Pix[di+3])*inv)
		}
	}
}

func clamp8(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v + 0.5)
}

func fillRect(img *image.RGBA, r image.Rectangle, c color.RGBA) {
	if c.A == 255 {
		r = r.Intersect(img.Bounds())
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				i := img.PixOffset(x, y)
				img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, 255
			}
		}
		return
	}
	blendRect(img, r, c)
}

func blendRect(img *image.RGBA, r image.Rectangle, c color.RGBA) {
	r = r.Intersect(img.Bounds())
	a := float64(c.A) / 255
	inv := 1 - a
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			i := img.PixOffset(x, y)
			img.Pix[i] = clamp8(float64(c.R)*a + float64(img.Pix[i])*inv)
			img.Pix[i+1] = clamp8(float64(c.G)*a + float64(img.Pix[i+1])*inv)
			img.Pix[i+2] = clamp8(float64(c.B)*a + float64(img.Pix[i+2])*inv)
			img.Pix[i+3] = clamp8(255*a + float64(img.Pix[i+3])*inv)
		}
	}
}

func strokeRect(img *image.RGBA, r image.Rectangle, c color.RGBA, w int) {
	fillRect(img, image.Rect(r.Min.X, r.Min.Y, r.Max.X, r.Min.Y+w), c)
	fillRect(img, image.Rect(r.Min.X, r.Max.Y-w, r.Max.X, r.Max.Y), c)
	fillRect(img, image.Rect(r.Min.X, r.Min.Y, r.Min.X+w, r.Max.Y), c)
	fillRect(img, image.Rect(r.Max.X-w, r.Min.Y, r.Max.X, r.Max.Y), c)
}

// drawText draws text with a dark outline so it's readable on any background. (x, y) is the baseline start.
func drawText(img *image.RGBA, x, y int, text string, c color.RGBA) {
	d := &font.Drawer{Dst: img, Face: basicfont.Face7x13}
	d.Src = image.NewUniform(color.RGBA{0, 0, 0, 255})
	for _, off := range [][2]int{{-1, 0}, {1, 0}, {0, -1}, {0, 1}} {
		d.Dot = fixed.P(x+off[0], y+off[1])
		d.DrawString(text)
	}
	d.Src = image.NewUniform(c)
	d.Dot = fixed.P(x, y)
	d.DrawString(text)
}

func encodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// renderPrefabSprite draws a single prefab into a new image at the given scale (used for previews and tile stacks).
func renderPrefabSprite(p *dmmprefab.Prefab, dir int, scale float64) (*image.RGBA, string) {
	iconSize := dmmap.WorldIconSize
	if iconSize <= 0 {
		iconSize = 32
	}
	icon, _ := p.Vars().Text("icon")
	state, _ := p.Vars().Text("icon_state")
	if dir == 0 {
		dir, _ = p.Vars().Int("dir")
	}
	sp := dmicon.Cache.GetSpriteOrPlaceholderV(icon, state, dir)
	w, h := sp.IconWidth(), sp.IconHeight()
	img := image.NewRGBA(image.Rect(0, 0, int(float64(max(w, iconSize))*scale), int(float64(max(h, iconSize))*scale)))
	fillRect(img, img.Bounds(), color.RGBA{40, 40, 46, 255})
	checker(img, int(8*scale))
	r, g, b, a := 1.0, 1.0, 1.0, 1.0
	if c, _ := p.Vars().Text("color"); c != "" {
		cr, cg, cb, _ := util.ParseColor(c).RGBA()
		r, g, b = float64(cr), float64(cg), float64(cb)
		a = float64(p.Vars().FloatV("alpha", 255)) / 255
	}
	if src, ok := sp.Image().(*image.NRGBA); ok {
		blendSprite(img, img.Bounds(), src, image.Rect(sp.X1, sp.Y1, sp.X2, sp.Y2), 0, float64(img.Bounds().Dy())-float64(h)*scale, scale, r, g, b, a)
	}
	return img, spriteStatus(p)
}

func checker(img *image.RGBA, size int) {
	if size < 2 {
		return
	}
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y += size {
		for x := b.Min.X; x < b.Max.X; x += size {
			if ((x/size)+(y/size))%2 == 0 {
				fillRect(img, image.Rect(x, y, x+size, y+size), color.RGBA{52, 52, 60, 255})
			}
		}
	}
}
