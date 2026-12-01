package mcpserver

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"sdmm/internal/dmapi/dm"
	"sdmm/internal/dmapi/dmenv"
	"sdmm/internal/dmapi/dmmap"
	"sdmm/internal/dmapi/dmmap/dmmdata"
	"sdmm/internal/dmapi/dmmap/dmmdata/dmmprefab"
	"sdmm/internal/dmapi/dmmsave"
	"sdmm/internal/util"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type loadEnvIn struct {
	Path string `json:"path" jsonschema:"path to the .dme file"`
}

type emptyIn struct{}

type listMapsIn struct {
	Filter string `json:"filter,omitempty" jsonschema:"case-insensitive substring to filter map paths"`
}

type searchTypesIn struct {
	Query string `json:"query" jsonschema:"case-insensitive text matched against type paths and names; space-separated words must all match"`
	Base  string `json:"base,omitempty" jsonschema:"restrict to subtypes of this path, e.g. /obj/machinery"`
	Limit int    `json:"limit,omitempty" jsonschema:"max results; default 50"`
}

type getTypeIn struct {
	Path    string `json:"path" jsonschema:"type path"`
	AllVars bool   `json:"all_vars,omitempty" jsonschema:"include inherited vars, not only the ones declared or overridden by this type"`
}

type subtypesIn struct {
	Path  string `json:"path" jsonschema:"type path"`
	Depth int    `json:"depth,omitempty" jsonschema:"how many levels down; default 1"`
	Limit int    `json:"limit,omitempty" jsonschema:"max results; default 200"`
}

type openMapIn struct {
	Path string `json:"path" jsonschema:"path to the .dmm file; the environment (.dme) is detected from parent folders if none is loaded"`
}

type createMapIn struct {
	Path      string        `json:"path" jsonschema:"path of the new .dmm file"`
	Width     int           `json:"width" jsonschema:"max x"`
	Height    int           `json:"height" jsonschema:"max y"`
	Levels    int           `json:"levels,omitempty" jsonschema:"z-level count; default 1"`
	Format    string        `json:"format,omitempty" jsonschema:"tgm (default) or dmm"`
	Turf      *InstanceSpec `json:"turf,omitempty" jsonschema:"turf to fill the map with; default world.turf"`
	Area      *InstanceSpec `json:"area,omitempty" jsonschema:"area to fill the map with; default world.area"`
	Overwrite bool          `json:"overwrite,omitempty" jsonschema:"allow overwriting an existing file"`
}

type closeMapIn struct {
	Map     string `json:"map,omitempty" jsonschema:"map id or path; optional when one map is open"`
	Discard bool   `json:"discard,omitempty" jsonschema:"close even if there are unsaved changes"`
}

type saveMapIn struct {
	Map          string `json:"map,omitempty" jsonschema:"map id or path; optional when one map is open"`
	Path         string `json:"path,omitempty" jsonschema:"save to another file (save as); default the map's own file"`
	Format       string `json:"format,omitempty" jsonschema:"initial (default: keep the file's format), tgm or dmm"`
	SanitizeVars bool   `json:"sanitize_vars,omitempty" jsonschema:"drop map-edited vars equal to the type defaults"`
	SkipValidate bool   `json:"skip_validation,omitempty" jsonschema:"save even if validate_map reports errors"`
}

type getTileIn struct {
	Map string `json:"map,omitempty" jsonschema:"map id or path; optional when one map is open"`
	X   int    `json:"x"`
	Y   int    `json:"y"`
	Z   int    `json:"z,omitempty" jsonschema:"default 1"`
}

type readRegionIn struct {
	Map string `json:"map,omitempty" jsonschema:"map id or path; optional when one map is open"`
	RegionArgs
	Types []string `json:"types,omitempty" jsonschema:"base types that make up a tile's key: any of area, turf, obj, mob (default turf, obj, mob)"`
}

type findIn struct {
	Map string `json:"map,omitempty" jsonschema:"map id or path; optional when one map is open"`
	RegionArgs
	AllLevels bool              `json:"all_levels,omitempty" jsonschema:"search every z-level (ignores the region)"`
	Path      string            `json:"path" jsonschema:"type to look for"`
	Subtypes  *bool             `json:"subtypes,omitempty" jsonschema:"include subtypes (default true)"`
	Vars      map[string]string `json:"vars,omitempty" jsonschema:"only instances whose effective var values equal these raw DM literals"`
	Limit     int               `json:"limit,omitempty" jsonschema:"max results; default 200"`
}

type mapInfoIn struct {
	Map string `json:"map,omitempty" jsonschema:"map id or path; optional when one map is open"`
	Top int    `json:"top,omitempty" jsonschema:"how many of the most common types to list per base type; default 15"`
}

type changesIn struct {
	Map   string `json:"map,omitempty" jsonschema:"map id or path; optional when one map is open"`
	Limit int    `json:"limit,omitempty" jsonschema:"max changed tiles to detail; default 50"`
}

func (s *Server) registerMapTools() {
	st := s.st

	addTool(s, "load_environment", "Load environment", "Parse a BYOND environment (.dme). Required before working with maps (open_map does it automatically). Large codebases take 10-60 seconds. Closes all open maps.", false,
		func(in loadEnvIn) (*mcp.CallToolResult, error) {
			dme, err := st.loadEnvironment(in.Path)
			if err != nil {
				return nil, err
			}
			return jsonResult(envInfo(dme))
		})

	addTool(s, "environment_info", "Environment info", "Show the loaded environment: root, type count, world settings (icon_size, turf, area).", true,
		func(emptyIn) (*mcp.CallToolResult, error) {
			dme, err := st.requireEnv()
			if err != nil {
				return nil, err
			}
			return jsonResult(envInfo(dme))
		})

	addTool(s, "list_maps", "List maps", "List .dmm files inside the environment root directory.", true,
		func(in listMapsIn) (*mcp.CallToolResult, error) {
			dme, err := st.requireEnv()
			if err != nil {
				return nil, err
			}
			var maps []string
			filter := strings.ToLower(in.Filter)
			_ = filepath.WalkDir(dme.RootDir, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules") {
					return filepath.SkipDir
				}
				if !d.IsDir() && filepath.Ext(path) == ".dmm" {
					rel, _ := filepath.Rel(dme.RootDir, path)
					if filter == "" || strings.Contains(strings.ToLower(rel), filter) {
						maps = append(maps, filepath.ToSlash(rel))
					}
				}
				return nil
			})
			sort.Strings(maps)
			return jsonResult(map[string]any{"root": dme.RootDir, "count": len(maps), "maps": maps})
		})

	addTool(s, "search_types", "Search types", "Find object types by path or name. Use it to discover what can be placed (e.g. query \"airlock\" with base /obj/machinery/door).", true,
		func(in searchTypesIn) (*mcp.CallToolResult, error) {
			dme, err := st.requireEnv()
			if err != nil {
				return nil, err
			}
			limit := in.Limit
			if limit <= 0 {
				limit = 50
			}
			words := strings.Fields(strings.ToLower(in.Query))
			type hit struct {
				path, name string
				score      int
			}
			var hits []hit
			for path, obj := range dme.Objects {
				if in.Base != "" && !isSubtype(path, in.Base) {
					continue
				}
				name, _ := obj.Vars.Text("name")
				hay := strings.ToLower(path + " " + name)
				ok := true
				for _, w := range words {
					if !strings.Contains(hay, w) {
						ok = false
						break
					}
				}
				if !ok {
					continue
				}
				score := len(path)
				last := strings.ToLower(dm.PathLast(path))
				for _, w := range words {
					if last == w {
						score -= 1000
					} else if strings.Contains(last, w) {
						score -= 100
					}
				}
				hits = append(hits, hit{path, name, score})
			}
			sort.Slice(hits, func(i, j int) bool {
				if hits[i].score != hits[j].score {
					return hits[i].score < hits[j].score
				}
				return hits[i].path < hits[j].path
			})
			total := len(hits)
			if len(hits) > limit {
				hits = hits[:limit]
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "%d match(es)", total)
			if total > limit {
				fmt.Fprintf(&sb, ", showing %d", limit)
			}
			sb.WriteString(":\n")
			for _, h := range hits {
				obj := dme.Objects[h.path]
				icon, _ := obj.Vars.Text("icon")
				state, _ := obj.Vars.Text("icon_state")
				fmt.Fprintf(&sb, "%s  name=%q icon=%s state=%q\n", h.path, h.name, icon, state)
			}
			return textResult(sb.String()), nil
		})

	addTool(s, "get_type", "Get type", "Describe a type: source location, parent, children and vars (own vars by default, all with all_vars).", true,
		func(in getTypeIn) (*mcp.CallToolResult, error) {
			dme, err := st.requireEnv()
			if err != nil {
				return nil, err
			}
			obj, ok := dme.Objects[in.Path]
			if !ok {
				return nil, fmt.Errorf("unknown type %q%s", in.Path, st.suggestTypes(in.Path))
			}
			res := map[string]any{
				"path":     obj.Path,
				"location": fmt.Sprintf("%s:%d", obj.Location.File, obj.Location.Line),
				"children": len(obj.DirectChildren),
			}
			if obj.Parent() != nil {
				res["parent"] = obj.Parent().Path
			}
			if len(obj.DirectChildren) > 0 && len(obj.DirectChildren) <= 50 {
				children := append([]string{}, obj.DirectChildren...)
				sort.Strings(children)
				res["direct_children"] = children
			}
			vars := map[string]string{}
			var readOnly []string
			collect := func(o *dmenv.Object) {
				for _, name := range o.Vars.Iterate() {
					if _, seen := vars[name]; seen {
						continue
					}
					vars[name], _ = obj.Vars.Value(name)
					if obj.Flags(name).ReadOnly() {
						readOnly = append(readOnly, name)
					}
				}
			}
			if in.AllVars {
				for o := obj; o != nil; o = o.Parent() {
					collect(o)
				}
			} else {
				collect(obj)
			}
			res["vars"] = vars
			if len(readOnly) > 0 {
				sort.Strings(readOnly)
				res["read_only_vars"] = readOnly
			}
			return jsonResult(res)
		})

	addTool(s, "list_subtypes", "List subtypes", "List subtypes of a type as an indented tree.", true,
		func(in subtypesIn) (*mcp.CallToolResult, error) {
			dme, err := st.requireEnv()
			if err != nil {
				return nil, err
			}
			obj, ok := dme.Objects[in.Path]
			if !ok {
				return nil, fmt.Errorf("unknown type %q%s", in.Path, st.suggestTypes(in.Path))
			}
			depth := max(in.Depth, 1)
			limit := in.Limit
			if limit <= 0 {
				limit = 200
			}
			var sb strings.Builder
			count := 0
			var walk func(o *dmenv.Object, d int)
			walk = func(o *dmenv.Object, d int) {
				children := append([]string{}, o.DirectChildren...)
				sort.Strings(children)
				for _, c := range children {
					if count >= limit {
						return
					}
					child := dme.Objects[c]
					count++
					fmt.Fprintf(&sb, "%s%s (%d children)\n", strings.Repeat("  ", d-1), c, len(child.DirectChildren))
					if d < depth {
						walk(child, d+1)
					}
				}
			}
			walk(obj, 1)
			if count >= limit {
				sb.WriteString("... (limit reached)\n")
			}
			if count == 0 {
				return textResult(in.Path + " has no subtypes."), nil
			}
			return textResult(sb.String()), nil
		})

	addTool(s, "open_map", "Open map", "Open a .dmm map for viewing/editing. Returns the map id used by other tools.", false,
		func(in openMapIn) (*mcp.CallToolResult, error) {
			m, err := st.openMap(in.Path)
			if err != nil {
				return nil, err
			}
			return jsonResult(mapSummary(m))
		})

	addTool(s, "create_map", "Create map", "Create a new .dmm file filled with a turf and an area, and open it.", false,
		func(in createMapIn) (*mcp.CallToolResult, error) {
			dme, err := st.requireEnv()
			if err != nil {
				return nil, err
			}
			path, err := filepath.Abs(in.Path)
			if err != nil {
				return nil, err
			}
			if filepath.Ext(path) != ".dmm" {
				return nil, fmt.Errorf("path must end with .dmm")
			}
			if _, err := os.Stat(path); err == nil && !in.Overwrite {
				return nil, fmt.Errorf("%s already exists: pass overwrite=true or use open_map", path)
			}
			levels := max(in.Levels, 1)
			if in.Width < 1 || in.Height < 1 || in.Width*in.Height*levels > 255*255*30 {
				return nil, fmt.Errorf("invalid map size %dx%dx%d", in.Width, in.Height, levels)
			}
			isTgm := true
			switch strings.ToLower(in.Format) {
			case "", "tgm":
			case "dmm", "dm":
				isTgm = false
			default:
				return nil, fmt.Errorf("unknown format %q: use tgm or dmm", in.Format)
			}
			area, turf := dmmap.BaseArea, dmmap.BaseTurf
			if in.Area != nil {
				if area, err = st.makePrefab(*in.Area); err != nil {
					return nil, err
				}
				if baseType(area.Path()) != "area" {
					return nil, fmt.Errorf("area must be an /area subtype")
				}
			}
			if in.Turf != nil {
				if turf, err = st.makePrefab(*in.Turf); err != nil {
					return nil, err
				}
				if baseType(turf.Path()) != "turf" {
					return nil, fmt.Errorf("turf must be a /turf subtype")
				}
			}
			_ = os.MkdirAll(filepath.Dir(path), os.ModePerm)
			for _, m := range st.maps {
				if strings.EqualFold(m.dmm.Path.Absolute, path) {
					return nil, fmt.Errorf("%s is open as %s: close it first", path, m.id)
				}
			}
			data := &dmmdata.DmmData{
				Filepath:   path,
				IsTgm:      isTgm,
				LineBreak:  "\n",
				KeyLength:  1,
				MaxX:       in.Width,
				MaxY:       in.Height,
				MaxZ:       levels,
				Dictionary: dmmdata.DataDictionary{"a": dmmdata.Prefabs{turf, area}},
				Grid:       make(dmmdata.DataGrid),
			}
			for z := 1; z <= levels; z++ {
				for y := 1; y <= in.Height; y++ {
					for x := 1; x <= in.Width; x++ {
						data.Grid[util.Point{X: x, Y: y, Z: z}] = "a"
					}
				}
			}
			if err := data.Save(); err != nil {
				return nil, fmt.Errorf("unable to write map: %w", err)
			}
			_ = dme
			m, err := st.openMap(path)
			if err != nil {
				return nil, err
			}
			return jsonResult(mapSummary(m))
		})

	addTool(s, "close_map", "Close map", "Close an open map. Fails on unsaved changes unless discard=true.", false,
		func(in closeMapIn) (*mcp.CallToolResult, error) {
			m, err := st.getMap(in.Map)
			if err != nil {
				return nil, err
			}
			if m.dirty() && !in.Discard {
				return nil, fmt.Errorf("map %s has unsaved changes: save_map first or pass discard=true", m.id)
			}
			st.closeMap(m.id)
			return textResult("Closed " + m.id + "."), nil
		})

	addTool(s, "list_open_maps", "List open maps", "List open maps with their ids, sizes and unsaved-changes status.", true,
		func(emptyIn) (*mcp.CallToolResult, error) {
			res := []map[string]any{}
			for _, id := range st.mapOrder {
				res = append(res, mapSummary(st.maps[id]))
			}
			return jsonResult(res)
		})

	addTool(s, "save_map", "Save map", "Validate and save a map to disk (in place or to a new path). Keeps the original format and reuses existing tile keys to minimise diffs. Refuses to save when validation finds errors unless skip_validation=true.", false,
		func(in saveMapIn) (*mcp.CallToolResult, error) {
			m, err := st.getMap(in.Map)
			if err != nil {
				return nil, err
			}
			cfg := dmmsave.Config{SanitizeVariables: in.SanitizeVars}
			switch strings.ToLower(in.Format) {
			case "", "initial":
				cfg.Format = dmmsave.FormatInitial
			case "tgm":
				cfg.Format = dmmsave.FormatTGM
			case "dmm", "dm":
				cfg.Format = dmmsave.FormatDM
			default:
				return nil, fmt.Errorf("unknown format %q: use initial, tgm or dmm", in.Format)
			}
			if !in.SkipValidate {
				report := st.validate(m, validateOpts{})
				if report.Errors > 0 {
					return nil, fmt.Errorf("validation found %d error(s); fix them or pass skip_validation=true:\n%s", report.Errors, report.text(5))
				}
			}
			path := m.dmm.Path.Absolute
			if in.Path != "" {
				if path, err = filepath.Abs(in.Path); err != nil {
					return nil, err
				}
				_ = os.MkdirAll(filepath.Dir(path), os.ModePerm)
			}
			if err := dmmsave.SaveE(st.dme, m.dmm, path, cfg); err != nil {
				return nil, err
			}
			if path == m.dmm.Path.Absolute {
				m.savedStateId = m.stateId
				saved := m.dmm.Copy()
				m.saved = &saved
				if cfg.Format != dmmsave.FormatInitial {
					m.isTgm = cfg.Format == dmmsave.FormatTGM
				}
				m.unknownTypes = map[string]int{}
			}
			info, _ := os.Stat(path)
			size := int64(0)
			if info != nil {
				size = info.Size()
			}
			return textResult(fmt.Sprintf("Saved %s to %s (%d bytes).", m.id, path, size)), nil
		})

	addTool(s, "map_info", "Map info", "Summarise a map: size, file, format, unsaved changes, undo/redo state and the most common types per base type and z-level.", true,
		func(in mapInfoIn) (*mcp.CallToolResult, error) {
			m, err := st.getMap(in.Map)
			if err != nil {
				return nil, err
			}
			top := in.Top
			if top <= 0 {
				top = 15
			}
			var sb strings.Builder
			sum, _ := jsonResult(mapSummary(m))
			sb.WriteString(sum.Content[0].(*mcp.TextContent).Text)
			baseTurf, baseArea := "", ""
			if dmmap.BaseTurf != nil {
				baseTurf, baseArea = dmmap.BaseTurf.Path(), dmmap.BaseArea.Path()
			}
			for z := 1; z <= m.dmm.MaxZ; z++ {
				counts := map[string]map[string]int{}
				x1, y1, x2, y2 := m.dmm.MaxX+1, m.dmm.MaxY+1, 0, 0
				for y := 1; y <= m.dmm.MaxY; y++ {
					for x := 1; x <= m.dmm.MaxX; x++ {
						built := false
						for _, i := range m.dmm.GetTile(util.Point{X: x, Y: y, Z: z}).Instances() {
							path := i.Prefab().Path()
							bt := baseType(path)
							if counts[bt] == nil {
								counts[bt] = map[string]int{}
							}
							counts[bt][path]++
							if (bt == "turf" && path != baseTurf) || (bt == "area" && path != baseArea) || bt == "obj" || bt == "mob" {
								built = true
							}
						}
						if built {
							x1, y1, x2, y2 = min(x1, x), min(y1, y), max(x2, x), max(y2, y)
						}
					}
				}
				fmt.Fprintf(&sb, "\n\nz=%d: ", z)
				if x2 == 0 {
					fmt.Fprintf(&sb, "empty (only %s / %s)", baseTurf, baseArea)
					continue
				}
				fmt.Fprintf(&sb, "content bounds x=%d..%d y=%d..%d (tiles differing from %s/%s or holding objs/mobs)", x1, x2, y1, y2, baseTurf, baseArea)
				for _, bt := range []string{"turf", "area", "obj", "mob"} {
					if counts[bt] == nil {
						continue
					}
					var parts []string
					for _, e := range topCounts(counts[bt], top) {
						parts = append(parts, fmt.Sprintf("%s x%d", e.Path, e.Count))
					}
					fmt.Fprintf(&sb, "\n  %s: %s", bt, strings.Join(parts, ", "))
				}
			}
			return textResult(sb.String()), nil
		})

	addTool(s, "map_changes", "Map changes", "List tiles changed since the map was opened or last saved.", true,
		func(in changesIn) (*mcp.CallToolResult, error) {
			m, err := st.getMap(in.Map)
			if err != nil {
				return nil, err
			}
			limit := in.Limit
			if limit <= 0 {
				limit = 50
			}
			changed := changedTiles(m)
			res := map[string]any{"changed_tiles": len(changed)}
			if m.saved.MaxX != m.dmm.MaxX || m.saved.MaxY != m.dmm.MaxY || m.saved.MaxZ != m.dmm.MaxZ {
				res["resized_from"] = fmt.Sprintf("%dx%dx%d", m.saved.MaxX, m.saved.MaxY, m.saved.MaxZ)
			}
			if len(changed) > 0 {
				b := boundsOf(changed)
				res["bounds"] = b
				var details []map[string]any
				for i, p := range changed {
					if i >= limit {
						break
					}
					d := map[string]any{"tile": fmt.Sprintf("%d,%d,%d", p.X, p.Y, p.Z), "now": describeTile(m.dmm.GetTile(p).Instances().Sorted().Prefabs())}
					if m.saved.HasTile(p) {
						d["before"] = describeTile(m.saved.GetTile(p).Instances().Sorted().Prefabs())
					}
					details = append(details, d)
				}
				res["tiles"] = details
			}
			return jsonResult(res)
		})

	addTool(s, "get_tile", "Get tile", "List every instance on a tile with its index, type, map-edited vars and key effective vars.", true,
		func(in getTileIn) (*mcp.CallToolResult, error) {
			m, err := st.getMap(in.Map)
			if err != nil {
				return nil, err
			}
			p, err := pointArgs(m.dmm, in.X, in.Y, in.Z)
			if err != nil {
				return nil, err
			}
			var list []map[string]any
			for idx, i := range m.dmm.GetTile(p).Instances() {
				list = append(list, describeInstance(idx, i.Prefab()))
			}
			return jsonResult(map[string]any{"tile": fmt.Sprintf("%d,%d,%d", p.X, p.Y, p.Z), "instances": list})
		})

	addTool(s, "read_region", "Read region as text", "Read a region as a text grid (north at the top) with a legend of tile contents, like a .dmm key dictionary. Use types to focus, e.g. [\"turf\"] to see the floor plan or [\"area\"] for zoning.", true,
		func(in readRegionIn) (*mcp.CallToolResult, error) {
			m, err := st.getMap(in.Map)
			if err != nil {
				return nil, err
			}
			r, err := in.region(m.dmm)
			if err != nil {
				return nil, err
			}
			if r.Count() > 100*100 {
				return nil, fmt.Errorf("region %s has %d tiles: read at most 10000 tiles at once", r, r.Count())
			}
			types := in.Types
			if len(types) == 0 {
				types = []string{"turf", "obj", "mob"}
			}
			typeSet, err := parseTypes(types)
			if err != nil {
				return nil, err
			}
			return textResult(readRegion(m, r, typeSet)), nil
		})

	addTool(s, "find_instances", "Find instances", "Find instances of a type on a map (optionally filtered by var values). Returns tile coordinates and instance indexes.", true,
		func(in findIn) (*mcp.CallToolResult, error) {
			m, err := st.getMap(in.Map)
			if err != nil {
				return nil, err
			}
			limit := in.Limit
			if limit <= 0 {
				limit = 200
			}
			var regions []Region
			if in.AllLevels {
				for z := 1; z <= m.dmm.MaxZ; z++ {
					regions = append(regions, Region{1, 1, m.dmm.MaxX, m.dmm.MaxY, z})
				}
			} else {
				r, err := in.region(m.dmm)
				if err != nil {
					return nil, err
				}
				regions = append(regions, r)
			}
			subtypes := in.Subtypes == nil || *in.Subtypes
			var found []string
			total := 0
			for _, r := range regions {
				for _, p := range r.Points() {
					for idx, i := range m.dmm.GetTile(p).Instances() {
						if !matchPath(i.Prefab().Path(), in.Path, subtypes) {
							continue
						}
						ok := true
						for name, want := range in.Vars {
							if v, _ := i.Prefab().Vars().Value(name); v != want {
								ok = false
								break
							}
						}
						if !ok {
							continue
						}
						total++
						if len(found) < limit {
							line := fmt.Sprintf("(%d,%d,%d) #%d %s", p.X, p.Y, p.Z, idx, i.Prefab().Path())
							if vs := varsString(i.Prefab()); vs != "" {
								line += " " + vs
							}
							found = append(found, line)
						}
					}
				}
			}
			header := fmt.Sprintf("%d instance(s) found", total)
			if total > limit {
				header += fmt.Sprintf(", showing %d", limit)
			}
			return textResult(header + "\n" + strings.Join(found, "\n")), nil
		})
}

func envInfo(dme *dmenv.Dme) map[string]any {
	world := dme.Objects["/world"]
	res := map[string]any{
		"dme":   dme.RootFile,
		"root":  dme.RootDir,
		"types": len(dme.Objects),
	}
	if world != nil {
		res["world_icon_size"] = dmmap.WorldIconSize
		res["world_turf"], _ = world.Vars.Value("turf")
		res["world_area"], _ = world.Vars.Value("area")
		if v, ok := world.Vars.Value("map_format"); ok {
			res["world_map_format"] = v
		}
	}
	return res
}

func mapSummary(m *openMap) map[string]any {
	format := "dmm"
	if m.isTgm {
		format = "tgm"
	}
	res := map[string]any{
		"map":         m.id,
		"file":        m.dmm.Path.Absolute,
		"size":        fmt.Sprintf("%dx%dx%d", m.dmm.MaxX, m.dmm.MaxY, m.dmm.MaxZ),
		"format":      format,
		"unsaved":     m.dirty(),
		"undo_steps":  m.stateId,
		"redo_steps":  m.maxStateId - m.stateId,
		"icon_size":   dmmap.WorldIconSize,
		"coordinates": "1-based; y=1 is the south row",
	}
	if len(m.unknownTypes) > 0 {
		res["unknown_types"] = m.unknownTypes
		res["warning"] = "the map uses types missing in the environment; they are dropped on save"
	}
	return res
}

type countEntry struct {
	Path  string `json:"path"`
	Count int    `json:"count"`
}

func topCounts(counts map[string]int, top int) []countEntry {
	res := make([]countEntry, 0, len(counts))
	for p, c := range counts {
		res = append(res, countEntry{p, c})
	}
	sort.Slice(res, func(i, j int) bool {
		if res[i].Count != res[j].Count {
			return res[i].Count > res[j].Count
		}
		return res[i].Path < res[j].Path
	})
	if len(res) > top {
		rest := 0
		for _, e := range res[top:] {
			rest += e.Count
		}
		res = append(res[:top], countEntry{fmt.Sprintf("(%d other types)", len(counts)-top), rest})
	}
	return res
}

func varsString(p *dmmprefab.Prefab) string {
	if p.Vars().Len() == 0 {
		return ""
	}
	parts := make([]string, 0, p.Vars().Len())
	for _, name := range p.Vars().Iterate() {
		v, _ := p.Vars().Value(name)
		parts = append(parts, name+" = "+v)
	}
	return "{" + strings.Join(parts, "; ") + "}"
}

func prefabString(p *dmmprefab.Prefab) string {
	return p.Path() + varsString(p)
}

func describeTile(prefabs dmmdata.Prefabs) []string {
	res := make([]string, 0, len(prefabs))
	for _, p := range prefabs {
		res = append(res, prefabString(p))
	}
	return res
}

var keyVars = []string{"name", "icon", "icon_state", "dir", "layer", "plane", "density", "opacity", "pixel_x", "pixel_y"}

func describeInstance(idx int, p *dmmprefab.Prefab) map[string]any {
	d := map[string]any{"index": idx, "path": p.Path()}
	if p.Vars().Len() > 0 {
		edited := map[string]string{}
		for _, name := range p.Vars().Iterate() {
			edited[name], _ = p.Vars().Value(name)
		}
		d["edited_vars"] = edited
	}
	eff := map[string]string{}
	for _, name := range keyVars {
		if v, ok := p.Vars().Value(name); ok && v != "null" {
			eff[name] = v
		}
	}
	d["vars"] = eff
	return d
}

func changedTiles(m *openMap) []util.Point {
	var changed []util.Point
	for _, t := range m.dmm.Tiles {
		if !m.saved.HasTile(t.Coord) {
			changed = append(changed, t.Coord)
			continue
		}
		if !m.saved.GetTile(t.Coord).Instances().Sorted().PrefabsEquals(t.Instances().Sorted()) {
			changed = append(changed, t.Coord)
		}
	}
	sort.Slice(changed, func(i, j int) bool {
		a, b := changed[i], changed[j]
		if a.Z != b.Z {
			return a.Z < b.Z
		}
		if a.Y != b.Y {
			return a.Y > b.Y
		}
		return a.X < b.X
	})
	return changed
}

func boundsOf(points []util.Point) map[string]int {
	b := map[string]int{"x": points[0].X, "y": points[0].Y, "x2": points[0].X, "y2": points[0].Y, "z": points[0].Z, "z2": points[0].Z}
	for _, p := range points {
		b["x"] = min(b["x"], p.X)
		b["y"] = min(b["y"], p.Y)
		b["z"] = min(b["z"], p.Z)
		b["x2"] = max(b["x2"], p.X)
		b["y2"] = max(b["y2"], p.Y)
		b["z2"] = max(b["z2"], p.Z)
	}
	return b
}

const keyAlphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

func readRegion(m *openMap, r Region, types map[string]bool) string {
	keyOf := map[string]string{}
	var legendOrder []string
	contentOf := map[string][]string{}
	grid := make([][]string, 0, r.Height())

	nextKey := func(n int, width int) string {
		if width == 1 {
			return string(keyAlphabet[n])
		}
		return string(keyAlphabet[n/len(keyAlphabet)]) + string(keyAlphabet[n%len(keyAlphabet)])
	}

	// First pass: collect unique contents.
	var contents [][]string
	for y := r.Y2; y >= r.Y1; y-- {
		var row []string
		for x := r.X1; x <= r.X2; x++ {
			var parts []string
			for _, p := range m.dmm.GetTile(util.Point{X: x, Y: y, Z: r.Z}).Instances().Sorted().Prefabs() {
				if types[baseType(p.Path())] {
					parts = append(parts, prefabString(p))
				}
			}
			sig := strings.Join(parts, ", ")
			if _, ok := contentOf[sig]; !ok {
				contentOf[sig] = parts
				legendOrder = append(legendOrder, sig)
			}
			row = append(row, sig)
		}
		contents = append(contents, row)
	}
	width := 1
	if len(legendOrder) > len(keyAlphabet) {
		width = 2
	}
	if len(legendOrder) > len(keyAlphabet)*len(keyAlphabet) {
		return fmt.Sprintf("region has %d unique tiles: too many to print, narrow the region or the types", len(legendOrder))
	}
	for idx, sig := range legendOrder {
		keyOf[sig] = nextKey(idx, width)
	}
	for _, row := range contents {
		keys := make([]string, 0, len(row))
		for _, sig := range row {
			keys = append(keys, keyOf[sig])
		}
		grid = append(grid, keys)
	}

	var sb strings.Builder
	var typeNames []string
	for _, t := range []string{"area", "turf", "obj", "mob"} {
		if types[t] {
			typeNames = append(typeNames, t)
		}
	}
	fmt.Fprintf(&sb, "Region %s of %s, showing %s. North is up; first row is y=%d.\n\nLegend:\n", r, m.id, strings.Join(typeNames, "+"), r.Y2)
	for _, sig := range legendOrder {
		content := sig
		if content == "" {
			content = "(nothing)"
		}
		fmt.Fprintf(&sb, "%s = %s\n", keyOf[sig], content)
	}
	sep := ""
	if width > 1 {
		sep = " "
	}
	yw := len(fmt.Sprint(r.Y2))
	// Column header: x coordinates every 5 tiles.
	fmt.Fprintf(&sb, "\nGrid (x=%d..%d):\n", r.X1, r.X2)
	for i, keys := range grid {
		fmt.Fprintf(&sb, "%*d| %s\n", yw, r.Y2-i, strings.Join(keys, sep))
	}
	return sb.String()
}
