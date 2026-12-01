package mcpserver

import (
	"fmt"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"sdmm/internal/app/render/bucket/level/chunk/unit"
	"sdmm/internal/dmapi/dm"
	"sdmm/internal/dmapi/dmicon"
	"sdmm/internal/dmapi/dmmap"
	"sdmm/internal/dmapi/dmmap/dmmdata/dmmprefab"
	"sdmm/internal/dmapi/dmmap/dmminstance"
	"sdmm/internal/util"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// RenderArgs are common rendering arguments.
type RenderArgs struct {
	Scale        float64   `json:"scale,omitempty" jsonschema:"output pixels per world pixel (1 = native 32px tiles, 0.25 = 8px tiles). Default: fit into max_size"`
	MaxSize      int       `json:"max_size,omitempty" jsonschema:"max output width/height in pixels when scale is omitted; default 1536"`
	Types        []string  `json:"types,omitempty" jsonschema:"base types to draw: any of area, turf, obj, mob (default turf, obj, mob; add area to see area icons, or use area_overlay)"`
	IncludePaths []string  `json:"include_paths,omitempty" jsonschema:"draw only these types and their subtypes"`
	ExcludePaths []string  `json:"exclude_paths,omitempty" jsonschema:"never draw these types and their subtypes"`
	MinLayer     *float64  `json:"min_layer,omitempty" jsonschema:"draw only instances with layer var >= this"`
	MaxLayer     *float64  `json:"max_layer,omitempty" jsonschema:"draw only instances with layer var <= this"`
	Planes       []float64 `json:"planes,omitempty" jsonschema:"draw only instances on these planes"`
	Grid         *bool     `json:"grid,omitempty" jsonschema:"draw the tile grid (default true)"`
	Labels       *bool     `json:"labels,omitempty" jsonschema:"draw x/y coordinate labels on the margins (default true)"`
	AreaOverlay  bool      `json:"area_overlay,omitempty" jsonschema:"tint tiles by area with borders between areas, and return a color legend"`
	OutputPath   string    `json:"output_path,omitempty" jsonschema:"also write the PNG to this file"`
}

func (a RenderArgs) opts(r Region, defaultTypes []string) (renderOpts, error) {
	types := a.Types
	if len(types) == 0 {
		types = defaultTypes
	}
	typeSet, err := parseTypes(types)
	if err != nil {
		return renderOpts{}, err
	}
	o := renderOpts{
		Region:      r,
		Scale:       a.Scale,
		MaxSize:     a.MaxSize,
		Types:       typeSet,
		Include:     a.IncludePaths,
		Exclude:     a.ExcludePaths,
		MinLayer:    a.MinLayer,
		MaxLayer:    a.MaxLayer,
		Grid:        a.Grid == nil || *a.Grid,
		Labels:      a.Labels == nil || *a.Labels,
		AreaOverlay: a.AreaOverlay,
	}
	if len(a.Planes) > 0 {
		o.Planes = map[float64]bool{}
		for _, p := range a.Planes {
			o.Planes[p] = true
		}
	}
	if a.Scale < 0 || a.Scale > 16 {
		return o, fmt.Errorf("scale must be between 0 and 16")
	}
	if a.MaxSize > 8192 {
		return o, fmt.Errorf("max_size must be at most 8192")
	}
	return o, nil
}

type renderMapIn struct {
	Map string `json:"map,omitempty" jsonschema:"map id or path; optional when one map is open"`
	RegionArgs
	RenderArgs
	HighlightPaths   []string `json:"highlight_paths,omitempty" jsonschema:"outline tiles containing these types (or subtypes)"`
	HighlightTiles   []string `json:"highlight_tiles,omitempty" jsonschema:"outline these tiles, as \"x,y\" strings"`
	HighlightChanges bool     `json:"highlight_changes,omitempty" jsonschema:"outline tiles changed since the map was opened or last saved"`
}

type renderLayersIn struct {
	Map string `json:"map,omitempty" jsonschema:"map id or path; optional when one map is open"`
	RegionArgs
	RenderArgs
	GroupBy    string `json:"group_by,omitempty" jsonschema:"how to split into panels: type (turf/obj/mob/area, default), plane, or layer (each distinct plane+layer pair)"`
	Cumulative bool   `json:"cumulative,omitempty" jsonschema:"each panel also includes all lower groups, showing how the scene builds up"`
	MaxPanels  int    `json:"max_panels,omitempty" jsonschema:"max images to return; default 12"`
}

type listLayersIn struct {
	Map string `json:"map,omitempty" jsonschema:"map id or path; optional when one map is open"`
	RegionArgs
	GroupBy string `json:"group_by,omitempty" jsonschema:"type, plane or layer (default layer)"`
}

type renderTileIn struct {
	Map    string  `json:"map,omitempty" jsonschema:"map id or path; optional when one map is open"`
	X      int     `json:"x"`
	Y      int     `json:"y"`
	Z      int     `json:"z,omitempty" jsonschema:"default 1"`
	Radius int     `json:"radius,omitempty" jsonschema:"neighbourhood radius in tiles; default 2"`
	Scale  float64 `json:"scale,omitempty" jsonschema:"default 3"`
}

type previewTypeIn struct {
	Path  string            `json:"path" jsonschema:"type path"`
	Vars  map[string]string `json:"vars,omitempty" jsonschema:"vars to apply (raw DM literals), e.g. icon_state or dir"`
	Dirs  bool              `json:"dirs,omitempty" jsonschema:"show all 4 cardinal directions (S, N, E, W) and diagonals if the state has 8"`
	Scale float64           `json:"scale,omitempty" jsonschema:"default 3"`
}

type iconInfoIn struct {
	Icon   string  `json:"icon" jsonschema:"icon file path relative to the environment root, e.g. icons/turf/floors.dmi"`
	Filter string  `json:"filter,omitempty" jsonschema:"only states containing this text"`
	Render bool    `json:"render,omitempty" jsonschema:"also return a contact sheet image of the states (first frame, south)"`
	Scale  float64 `json:"scale,omitempty" jsonschema:"contact sheet scale; default 2"`
}

var defaultRenderTypes = []string{"turf", "obj", "mob"}

func imageContent(img image.Image) (*mcp.ImageContent, error) {
	data, err := encodePNG(img)
	if err != nil {
		return nil, err
	}
	return &mcp.ImageContent{Data: data, MIMEType: "image/png"}, nil
}

func writePNG(path string, img image.Image) error {
	data, err := encodePNG(img)
	if err != nil {
		return err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	_ = os.MkdirAll(filepath.Dir(abs), os.ModePerm)
	return os.WriteFile(abs, data, 0o644)
}

func missingText(missing map[string]int) string {
	if len(missing) == 0 {
		return ""
	}
	var keys []string
	for k := range missing {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) > 10 {
		keys = keys[:10]
	}
	return fmt.Sprintf(" Missing sprites drawn as placeholders: %s.", strings.Join(keys, ", "))
}

func parseTile(s string, z int) (util.Point, error) {
	parts := strings.Split(strings.Trim(strings.TrimSpace(s), "()"), ",")
	if len(parts) < 2 || len(parts) > 3 {
		return util.Point{}, fmt.Errorf("bad tile %q: use \"x,y\"", s)
	}
	nums := make([]int, len(parts))
	for i, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			return util.Point{}, fmt.Errorf("bad tile %q: use \"x,y\"", s)
		}
		nums[i] = n
	}
	if len(nums) == 3 {
		z = nums[2]
	}
	return util.Point{X: nums[0], Y: nums[1], Z: z}, nil
}

// layerGroup describes a set of instances grouped for layer inspection.
type layerGroup struct {
	key       string
	sortKey   float64
	match     func(p *dmmprefab.Prefab) bool
	count     int
	typeCount map[string]int
}

func groupKey(groupBy string, p *dmmprefab.Prefab) (string, float64) {
	plane := float64(p.Vars().FloatV("plane", 0))
	layer := float64(p.Vars().FloatV("layer", 0))
	switch groupBy {
	case "type":
		order := map[string]float64{"turf": 1, "obj": 2, "mob": 3, "area": 4}
		bt := baseType(p.Path())
		return bt, order[bt]
	case "plane":
		return "plane " + strconv.FormatFloat(plane, 'f', -1, 64), plane
	default:
		return fmt.Sprintf("plane %s layer %s", strconv.FormatFloat(plane, 'f', -1, 64), strconv.FormatFloat(layer, 'f', -1, 64)), plane*100000 + layer
	}
}

func collectGroups(m *openMap, r Region, groupBy string, types map[string]bool) []*layerGroup {
	groups := map[string]*layerGroup{}
	for _, p := range r.Points() {
		for _, i := range m.dmm.GetTile(p).Instances() {
			pf := i.Prefab()
			if types != nil && !types[baseType(pf.Path())] {
				continue
			}
			key, sk := groupKey(groupBy, pf)
			g, ok := groups[key]
			if !ok {
				k := key
				gb := groupBy
				g = &layerGroup{key: key, sortKey: sk, typeCount: map[string]int{}, match: func(p *dmmprefab.Prefab) bool {
					kk, _ := groupKey(gb, p)
					return kk == k
				}}
				groups[key] = g
			}
			g.count++
			g.typeCount[pf.Path()]++
		}
	}
	res := make([]*layerGroup, 0, len(groups))
	for _, g := range groups {
		res = append(res, g)
	}
	sort.Slice(res, func(i, j int) bool { return res[i].sortKey < res[j].sortKey })
	return res
}

func normGroupBy(s, def string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return def, nil
	}
	switch s {
	case "type", "plane", "layer":
		return s, nil
	}
	return "", fmt.Errorf("unknown group_by %q: use type, plane or layer", s)
}

func (s *Server) registerRenderTools() {
	st := s.st

	addTool(s, "render_map", "Render map", "Render a map region (or a whole z-level) to a PNG exactly as the editor draws it: sprites with dir, pixel offsets, color/alpha, ordered by plane and layer. North is up. Supports filtering by base type, path, layer and plane, coordinate grid/labels, area overlay and highlights.", true,
		func(in renderMapIn) (*mcp.CallToolResult, error) {
			m, err := st.getMap(in.Map)
			if err != nil {
				return nil, err
			}
			r, err := in.region(m.dmm)
			if err != nil {
				return nil, err
			}
			o, err := in.opts(r, defaultRenderTypes)
			if err != nil {
				return nil, err
			}
			o.HighlightPaths = in.HighlightPaths
			if len(in.HighlightTiles) > 0 || in.HighlightChanges {
				o.HighlightTiles = map[util.Point]bool{}
				for _, t := range in.HighlightTiles {
					p, err := parseTile(t, r.Z)
					if err != nil {
						return nil, err
					}
					o.HighlightTiles[p] = true
				}
				if in.HighlightChanges {
					for _, p := range changedTiles(m) {
						o.HighlightTiles[p] = true
					}
				}
			}
			if o.Scale > 0 {
				tile := float64(dmmap.WorldIconSize) * o.Scale
				if px := float64(r.Width()) * tile * float64(r.Height()) * tile; px > 40e6 {
					return nil, fmt.Errorf("output would be %.0f megapixels: lower scale, shrink the region, or omit scale to fit max_size", px/1e6)
				}
			}
			res := renderMap(m.dmm, o)
			ic, err := imageContent(res.Image)
			if err != nil {
				return nil, err
			}
			text := fmt.Sprintf("Rendered %s of %s: %dx%d px, scale %.3g (%.3g px per tile), %d sprites.", r, m.id, res.Image.Bounds().Dx(), res.Image.Bounds().Dy(), res.Scale, res.TilePx, res.Sprites)
			if res.Highlighted > 0 {
				text += fmt.Sprintf(" %d tile(s) highlighted.", res.Highlighted)
			}
			text += missingText(res.Missing)
			if len(res.AreaLegend) > 0 {
				var parts []string
				for _, a := range res.AreaLegend {
					parts = append(parts, fmt.Sprintf("%s %s (%d)", a.Color, a.Area, a.Tiles))
				}
				text += "\nArea legend: " + strings.Join(parts, "; ")
			}
			if in.OutputPath != "" {
				if err := writePNG(in.OutputPath, res.Image); err != nil {
					return nil, err
				}
				text += "\nSaved to " + in.OutputPath
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}, ic}}, nil
		})

	addTool(s, "list_layers", "List layers", "List the visual layers present in a region: groups of instances by type, plane, or plane+layer, with counts and the most common types. Use before render_layers.", true,
		func(in listLayersIn) (*mcp.CallToolResult, error) {
			m, err := st.getMap(in.Map)
			if err != nil {
				return nil, err
			}
			r, err := in.region(m.dmm)
			if err != nil {
				return nil, err
			}
			groupBy, err := normGroupBy(in.GroupBy, "layer")
			if err != nil {
				return nil, err
			}
			groups := collectGroups(m, r, groupBy, nil)
			var sb strings.Builder
			fmt.Fprintf(&sb, "%d group(s) in %s, bottom to top:\n", len(groups), r)
			for _, g := range groups {
				fmt.Fprintf(&sb, "- %s: %d instance(s): ", g.key, g.count)
				var parts []string
				for _, e := range topCounts(g.typeCount, 5) {
					parts = append(parts, fmt.Sprintf("%s x%d", e.Path, e.Count))
				}
				sb.WriteString(strings.Join(parts, ", ") + "\n")
			}
			return textResult(sb.String()), nil
		})

	addTool(s, "render_layers", "Render layers separately", "Render a region once per visual layer group (base type, plane, or plane+layer) so every layer can be inspected in isolation, including ones hidden underneath others. Returns one labelled image per group.", true,
		func(in renderLayersIn) (*mcp.CallToolResult, error) {
			m, err := st.getMap(in.Map)
			if err != nil {
				return nil, err
			}
			r, err := in.region(m.dmm)
			if err != nil {
				return nil, err
			}
			groupBy, err := normGroupBy(in.GroupBy, "type")
			if err != nil {
				return nil, err
			}
			types := in.Types
			if len(types) == 0 {
				types = []string{"area", "turf", "obj", "mob"}
			}
			if in.MaxSize == 0 && in.Scale == 0 {
				in.MaxSize = 768
			}
			base, err := in.opts(r, types)
			if err != nil {
				return nil, err
			}
			groups := collectGroups(m, r, groupBy, base.Types)
			maxPanels := in.MaxPanels
			if maxPanels <= 0 {
				maxPanels = 12
			}
			content := []mcp.Content{}
			var summary strings.Builder
			fmt.Fprintf(&summary, "%d group(s) by %s in %s (bottom to top)", len(groups), groupBy, r)
			if len(groups) > maxPanels {
				fmt.Fprintf(&summary, "; showing the first %d, raise max_panels or narrow the filters for more", maxPanels)
			}
			summary.WriteString(".\n")
			for idx, g := range groups {
				if idx >= maxPanels {
					break
				}
				o := base
				if in.Cumulative {
					upTo := g.sortKey
					o.Filter = func(p *dmmprefab.Prefab) bool {
						_, sk := groupKey(groupBy, p)
						return sk <= upTo
					}
				} else {
					o.Filter = g.match
				}
				o.Title = fmt.Sprintf("%d/%d %s", idx+1, len(groups), g.key)
				if in.Cumulative {
					o.Title += " (cumulative)"
				}
				res := renderMap(m.dmm, o)
				ic, err := imageContent(res.Image)
				if err != nil {
					return nil, err
				}
				var parts []string
				for _, e := range topCounts(g.typeCount, 4) {
					parts = append(parts, fmt.Sprintf("%s x%d", e.Path, e.Count))
				}
				fmt.Fprintf(&summary, "Panel %d: %s, %d instance(s): %s.%s\n", idx+1, g.key, g.count, strings.Join(parts, ", "), missingText(res.Missing))
				content = append(content, &mcp.TextContent{Text: fmt.Sprintf("Panel %d: %s", idx+1, g.key)}, ic)
				if in.OutputPath != "" {
					ext := filepath.Ext(in.OutputPath)
					p := strings.TrimSuffix(in.OutputPath, ext) + fmt.Sprintf("_%02d", idx+1) + ext
					if err := writePNG(p, res.Image); err != nil {
						return nil, err
					}
				}
			}
			return &mcp.CallToolResult{Content: append([]mcp.Content{&mcp.TextContent{Text: summary.String()}}, content...)}, nil
		})

	addTool(s, "render_tile", "Render tile close-up", "Zoomed render of a tile and its neighbourhood (centre outlined), plus a strip with every instance of the tile drawn separately in stacking order with its index. Use it to inspect exactly what is on a tile.", true,
		func(in renderTileIn) (*mcp.CallToolResult, error) {
			m, err := st.getMap(in.Map)
			if err != nil {
				return nil, err
			}
			p, err := pointArgs(m.dmm, in.X, in.Y, in.Z)
			if err != nil {
				return nil, err
			}
			radius := in.Radius
			if radius <= 0 {
				radius = 2
			}
			scale := in.Scale
			if scale <= 0 {
				scale = 3
			}
			r := Region{X1: max(p.X-radius, 1), Y1: max(p.Y-radius, 1), X2: min(p.X+radius, m.dmm.MaxX), Y2: min(p.Y+radius, m.dmm.MaxY), Z: p.Z}
			typeSet, _ := parseTypes(defaultRenderTypes)
			res := renderMap(m.dmm, renderOpts{Region: r, Scale: scale, Types: typeSet, Grid: true, Labels: true,
				HighlightTiles: map[util.Point]bool{p: true}, HighlightColor: color.RGBA{255, 220, 0, 255}})
			ic, err := imageContent(res.Image)
			if err != nil {
				return nil, err
			}

			// Stack strip: each instance separately, in draw order.
			instances := m.dmm.GetTile(p).Instances()
			type stackItem struct {
				idx   int
				layer float32
				pf    *dmmprefab.Prefab
			}
			var items []stackItem
			for idx, i := range instances {
				items = append(items, stackItem{idx, layerOf(i.Prefab()), i.Prefab()})
			}
			sort.SliceStable(items, func(i, j int) bool { return items[i].layer < items[j].layer })
			cell := 0
			var sprites []*image.RGBA
			var lines []string
			for _, it := range items {
				img, missing := renderPrefabSprite(it.pf, 0, scale)
				sprites = append(sprites, img)
				cell = max(cell, img.Bounds().Dx(), img.Bounds().Dy())
				line := fmt.Sprintf("#%d %s", it.idx, prefabString(it.pf))
				if missing != "" {
					line += " [missing sprite " + missing + "]"
				}
				lines = append(lines, line)
			}
			strip := image.NewRGBA(image.Rect(0, 0, max(1, len(sprites)*(cell+4)+4), cell+22))
			fillRect(strip, strip.Bounds(), colBackground)
			for n, sp := range sprites {
				x := 4 + n*(cell+4)
				drawSub(strip, sp, x, 4+cell-sp.Bounds().Dy())
				drawText(strip, x+2, cell+18, "#"+strconv.Itoa(items[n].idx), colText)
			}
			sc, err := imageContent(strip)
			if err != nil {
				return nil, err
			}
			text := fmt.Sprintf("Tile (%d,%d,%d) of %s, outlined in yellow. Stack bottom to top:\n%s", p.X, p.Y, p.Z, m.id, strings.Join(lines, "\n"))
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}, ic, sc}}, nil
		})

	addTool(s, "preview_type", "Preview type", "Render how a type (optionally with vars such as icon_state or dir) looks when placed, before putting it on a map.", true,
		func(in previewTypeIn) (*mcp.CallToolResult, error) {
			pf, err := st.makePrefab(InstanceSpec{Path: in.Path, Vars: in.Vars})
			if err != nil {
				return nil, err
			}
			scale := in.Scale
			if scale <= 0 {
				scale = 3
			}
			dirs := []int{0}
			labels := []string{""}
			if in.Dirs {
				dirs = []int{dm.DirSouth, dm.DirNorth, dm.DirEast, dm.DirWest}
				labels = []string{"S", "N", "E", "W"}
				icon, _ := pf.Vars().Text("icon")
				state, _ := pf.Vars().Text("icon_state")
				if s, err := dmicon.Cache.GetState(icon, state); err == nil && s.Dirs >= 8 {
					dirs = append(dirs, dm.DirSoutheast, dm.DirSouthwest, dm.DirNortheast, dm.DirNorthwest)
					labels = append(labels, "SE", "SW", "NE", "NW")
				}
			}
			var imgs []*image.RGBA
			missing := ""
			cell := 0
			for _, d := range dirs {
				img, miss := renderPrefabSprite(pf, d, scale)
				missing = miss
				imgs = append(imgs, img)
				cell = max(cell, img.Bounds().Dx(), img.Bounds().Dy())
			}
			labelH := 0
			if in.Dirs {
				labelH = 16
			}
			out := image.NewRGBA(image.Rect(0, 0, len(imgs)*(cell+4)+4, cell+8+labelH))
			fillRect(out, out.Bounds(), colBackground)
			for n, img := range imgs {
				x := 4 + n*(cell+4)
				drawSub(out, img, x, 4+cell-img.Bounds().Dy())
				if in.Dirs {
					drawText(out, x+2, cell+18, labels[n], colText)
				}
			}
			ic, err := imageContent(out)
			if err != nil {
				return nil, err
			}
			icon, _ := pf.Vars().Text("icon")
			state, _ := pf.Vars().Text("icon_state")
			text := fmt.Sprintf("%s: icon '%s', icon_state %q.", prefabString(pf), icon, state)
			if missing != "" {
				text += " Missing sprite (" + missing + "), drawn as a placeholder."
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}, ic}}, nil
		})

	addTool(s, "icon_info", "Icon info", "List the states of a .dmi icon file (with dir and frame counts), optionally with a labelled contact sheet image.", true,
		func(in iconInfoIn) (*mcp.CallToolResult, error) {
			if _, err := st.requireEnv(); err != nil {
				return nil, err
			}
			icon := strings.Trim(in.Icon, "'\"")
			dmi, err := dmicon.Cache.Get(icon)
			if err != nil || dmi == nil {
				return nil, fmt.Errorf("unable to load icon %q (paths are relative to the environment root): %v", icon, err)
			}
			var names []string
			for name := range dmi.States {
				if in.Filter == "" || strings.Contains(strings.ToLower(name), strings.ToLower(in.Filter)) {
					names = append(names, name)
				}
			}
			sort.Strings(names)
			var sb strings.Builder
			fmt.Fprintf(&sb, "%s: %dx%d, %d state(s)", icon, dmi.IconWidth, dmi.IconHeight, len(dmi.States))
			if in.Filter != "" {
				fmt.Fprintf(&sb, ", %d matching", len(names))
			}
			sb.WriteString("\n")
			for _, n := range names {
				s := dmi.States[n]
				fmt.Fprintf(&sb, "%q dirs=%d frames=%d\n", n, s.Dirs, s.Frames)
			}
			content := []mcp.Content{&mcp.TextContent{Text: sb.String()}}
			if in.Render && len(names) > 0 {
				scale := in.Scale
				if scale <= 0 {
					scale = 2
				}
				shown := names
				if len(shown) > 64 {
					shown = shown[:64]
				}
				cw := int(float64(dmi.IconWidth)*scale) + 8
				cw = max(cw, 112)
				ch := int(float64(dmi.IconHeight)*scale) + 22
				cols := min(len(shown), 8)
				rows := (len(shown) + cols - 1) / cols
				sheet := image.NewRGBA(image.Rect(0, 0, cols*cw, rows*ch))
				fillRect(sheet, sheet.Bounds(), colBackground)
				for n, name := range shown {
					s := dmi.States[name]
					sp := s.Sprite()
					x := (n%cols)*cw + 4
					y := (n/cols)*ch + 2
					if src, ok := sp.Image().(*image.NRGBA); ok {
						blendSprite(sheet, sheet.Bounds(), src, image.Rect(sp.X1, sp.Y1, sp.X2, sp.Y2), float64(x), float64(y), scale, 1, 1, 1, 1)
					}
					label := name
					if label == "" {
						label = "(blank)"
					}
					if len(label) > (cw-4)/7 {
						label = label[:max((cw-4)/7-1, 1)] + "~"
					}
					drawText(sheet, x, y+ch-8, label, colText)
				}
				ic, err := imageContent(sheet)
				if err != nil {
					return nil, err
				}
				content = append(content, ic)
				if len(names) > len(shown) {
					content = append(content, &mcp.TextContent{Text: fmt.Sprintf("Contact sheet shows the first %d states; use filter to see others.", len(shown))})
				}
			}
			return &mcp.CallToolResult{Content: content}, nil
		})
}

func drawSub(dst, src *image.RGBA, x, y int) {
	b := src.Bounds()
	for sy := b.Min.Y; sy < b.Max.Y; sy++ {
		for sx := b.Min.X; sx < b.Max.X; sx++ {
			dx, dy := x+sx-b.Min.X, y+sy-b.Min.Y
			if !(image.Point{dx, dy}.In(dst.Bounds())) {
				continue
			}
			si := src.PixOffset(sx, sy)
			di := dst.PixOffset(dx, dy)
			copy(dst.Pix[di:di+4], src.Pix[si:si+4])
		}
	}
}

// layerOf returns the editor's draw order key for a prefab (plane, layer, base type).
func layerOf(p *dmmprefab.Prefab) float32 {
	return unit.Make(1, 1, dmminstance.New(util.Point{X: 1, Y: 1, Z: 1}, p), dmmap.WorldIconSize).Layer()
}
