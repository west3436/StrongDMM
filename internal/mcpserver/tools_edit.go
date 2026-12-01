package mcpserver

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"sdmm/internal/dmapi/dmmap"
	"sdmm/internal/dmapi/dmmap/dmmdata"
	"sdmm/internal/dmapi/dmmap/dmmdata/dmmprefab"
	"sdmm/internal/dmapi/dmmap/dmminstance"
	"sdmm/internal/dmapi/dmmsnap"
	"sdmm/internal/util"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// placePrefabs puts prefabs on a tile: turfs and areas replace the existing ones, movables are added on top.
func placePrefabs(tile *dmmap.Tile, prefabs dmmdata.Prefabs, clearMovables bool) {
	if clearMovables {
		removeFromTile(tile, func(i *dmminstance.Instance) bool {
			t := baseType(i.Prefab().Path())
			return t == "obj" || t == "mob"
		})
	}
	for _, p := range prefabs {
		switch baseType(p.Path()) {
		case "turf":
			tile.InstancesRemoveByPath("/turf")
		case "area":
			tile.InstancesRemoveByPath("/area")
		}
		tile.InstancesAdd(p)
	}
	tile.InstancesRegenerate()
}

func removeFromTile(tile *dmmap.Tile, match func(i *dmminstance.Instance) bool) int {
	kept := make(dmmap.Instances, 0, len(tile.Instances()))
	removed := 0
	for _, i := range tile.Instances() {
		if match(i) {
			removed++
		} else {
			kept = append(kept, i)
		}
	}
	if removed > 0 {
		tile.Set(kept)
		tile.InstancesRegenerate()
	}
	return removed
}

func (st *state) makePrefabs(specs []InstanceSpec) (dmmdata.Prefabs, error) {
	prefabs := make(dmmdata.Prefabs, 0, len(specs))
	for idx, spec := range specs {
		p, err := st.makePrefab(spec)
		if err != nil {
			return nil, fmt.Errorf("instance #%d: %w", idx, err)
		}
		prefabs = append(prefabs, p)
	}
	return prefabs, nil
}

func editSummary(m *openMap, changed int, extra string) *mcp.CallToolResult {
	msg := fmt.Sprintf("%d tile(s) changed on %s (undo step %d).", changed, m.id, m.stateId)
	if changed == 0 {
		msg = "No tiles changed."
	}
	if extra != "" {
		msg += " " + extra
	}
	return textResult(msg)
}

type placeIn struct {
	Map string `json:"map,omitempty" jsonschema:"map id or path; optional when one map is open"`
	RegionArgs
	Instances []InstanceSpec `json:"instances" jsonschema:"objects to place on every tile of the region, in order"`
	Shape     string         `json:"shape,omitempty" jsonschema:"fill (default) places on every tile of the region; outline places only on the border tiles of the region (handy for walls)"`
	ClearObjs bool           `json:"clear_objs,omitempty" jsonschema:"remove existing /obj and /mob instances from the tiles before placing"`
}

type paintIn struct {
	Map    string                    `json:"map,omitempty" jsonschema:"map id or path; optional when one map is open"`
	X      int                       `json:"x" jsonschema:"x of the template's top-left (north-west) tile"`
	Y      int                       `json:"y" jsonschema:"y of the template's top-left (north-west) tile; following rows go south (y decreases)"`
	Z      int                       `json:"z,omitempty" jsonschema:"z-level; default 1"`
	Rows   []string                  `json:"rows" jsonschema:"template rows, first row is the northmost; one character per tile"`
	Legend map[string][]InstanceSpec `json:"legend" jsonschema:"character -> instances to place on tiles marked with it. Characters missing from the legend (e.g. space or '.') leave tiles untouched"`
	// ClearObjs removes existing movables from painted tiles.
	ClearObjs bool `json:"clear_objs,omitempty" jsonschema:"remove existing /obj and /mob instances from every painted tile before placing"`
}

type removeIn struct {
	Map string `json:"map,omitempty" jsonschema:"map id or path; optional when one map is open"`
	RegionArgs
	Path     string `json:"path" jsonschema:"type to remove, e.g. /obj/item; removing a turf/area restores world.turf/world.area"`
	Subtypes *bool  `json:"subtypes,omitempty" jsonschema:"also remove subtypes of path (default true)"`
	Index    *int   `json:"index,omitempty" jsonschema:"remove only the instance with this index on a single tile (see get_tile); it must match path"`
}

type setTileIn struct {
	Map string `json:"map,omitempty" jsonschema:"map id or path; optional when one map is open"`
	RegionArgs
	Instances []InstanceSpec `json:"instances" jsonschema:"full new content of every tile in the region; missing turf/area are filled with world.turf/world.area"`
}

type editVarsIn struct {
	Map string `json:"map,omitempty" jsonschema:"map id or path; optional when one map is open"`
	RegionArgs
	Path     string            `json:"path" jsonschema:"type of the instances to edit"`
	Subtypes bool              `json:"subtypes,omitempty" jsonschema:"also edit subtypes of path (default false)"`
	Index    *int              `json:"index,omitempty" jsonschema:"edit only the instance with this index on a single tile (see get_tile)"`
	Set      map[string]string `json:"set,omitempty" jsonschema:"vars to set, as raw DM literals"`
	Unset    []string          `json:"unset,omitempty" jsonschema:"map-edited vars to remove (revert to the type default)"`
}

type replaceTypeIn struct {
	Map string `json:"map,omitempty" jsonschema:"map id or path; optional when one map is open"`
	RegionArgs
	From     string            `json:"from" jsonschema:"type to replace"`
	To       string            `json:"to" jsonschema:"new type"`
	Subtypes bool              `json:"subtypes,omitempty" jsonschema:"also replace subtypes of from (default false)"`
	KeepVars bool              `json:"keep_vars,omitempty" jsonschema:"keep map-edited vars of replaced instances (when valid for the new type)"`
	Vars     map[string]string `json:"vars,omitempty" jsonschema:"vars to set on the new instances"`
}

type copyRegionIn struct {
	Map string `json:"map,omitempty" jsonschema:"destination map id or path; optional when one map is open"`
	RegionArgs
	SrcMap string   `json:"src_map,omitempty" jsonschema:"source map id or path; default the destination map"`
	ToX    int      `json:"to_x" jsonschema:"destination x of the region's south-west corner"`
	ToY    int      `json:"to_y" jsonschema:"destination y of the region's south-west corner"`
	ToZ    int      `json:"to_z,omitempty" jsonschema:"destination z; default the source z"`
	Move   bool     `json:"move,omitempty" jsonschema:"cut instead of copy: the source tiles are cleared (same map only)"`
	Types  []string `json:"types,omitempty" jsonschema:"base types to copy: any of area, turf, obj, mob (default all). Not copied types keep their destination content"`
}

type resizeIn struct {
	Map    string `json:"map,omitempty" jsonschema:"map id or path; optional when one map is open"`
	Width  int    `json:"width" jsonschema:"new max x"`
	Height int    `json:"height" jsonschema:"new max y"`
	Levels int    `json:"levels,omitempty" jsonschema:"new z-level count; default unchanged"`
}

type mapRefIn struct {
	Map string `json:"map,omitempty" jsonschema:"map id or path; optional when one map is open"`
}

type undoIn struct {
	Map   string `json:"map,omitempty" jsonschema:"map id or path; optional when one map is open"`
	Steps int    `json:"steps,omitempty" jsonschema:"how many steps; default 1"`
}

func outlineContains(r Region, p util.Point) bool {
	return p.X == r.X1 || p.X == r.X2 || p.Y == r.Y1 || p.Y == r.Y2
}

func (s *Server) registerEditTools() {
	st := s.st

	addTool(s, "place", "Place objects", "Place instances on every tile of a region (or one tile). Turfs/areas replace existing ones; objs/mobs are added on top. shape=outline draws only the border (e.g. walls around a room).", false,
		func(in placeIn) (*mcp.CallToolResult, error) {
			m, err := st.getMap(in.Map)
			if err != nil {
				return nil, err
			}
			if len(in.Instances) == 0 {
				return nil, fmt.Errorf("instances is empty")
			}
			if in.X == 0 && in.Y == 0 && in.X2 == 0 && in.Y2 == 0 {
				return nil, fmt.Errorf("x and y are required")
			}
			r, err := in.region(m.dmm)
			if err != nil {
				return nil, err
			}
			prefabs, err := st.makePrefabs(in.Instances)
			if err != nil {
				return nil, err
			}
			outline := strings.EqualFold(in.Shape, "outline")
			if in.Shape != "" && !outline && !strings.EqualFold(in.Shape, "fill") {
				return nil, fmt.Errorf("unknown shape %q: use fill or outline", in.Shape)
			}
			for _, p := range r.Points() {
				if outline && !outlineContains(r, p) {
					continue
				}
				placePrefabs(m.dmm.GetTile(p), prefabs, in.ClearObjs)
			}
			return editSummary(m, m.commit(), ""), nil
		})

	addTool(s, "paint", "Paint ASCII template", "Paint tiles from an ASCII template: each character of rows maps through legend to instances placed like in `place`. Rows go from north to south starting at (x, y). Great for laying out rooms in one call.", false,
		func(in paintIn) (*mcp.CallToolResult, error) {
			m, err := st.getMap(in.Map)
			if err != nil {
				return nil, err
			}
			z := in.Z
			if z == 0 {
				z = 1
			}
			legend := make(map[rune]dmmdata.Prefabs, len(in.Legend))
			for key, specs := range in.Legend {
				if utf8.RuneCountInString(key) != 1 {
					return nil, fmt.Errorf("legend key %q must be exactly one character", key)
				}
				prefabs, err := st.makePrefabs(specs)
				if err != nil {
					return nil, fmt.Errorf("legend %q: %w", key, err)
				}
				r, _ := utf8.DecodeRuneInString(key)
				legend[r] = prefabs
			}
			var outOfBounds int
			var unknownChars = map[rune]bool{}
			for rowIdx, row := range in.Rows {
				y := in.Y - rowIdx
				colIdx := 0
				for _, ch := range row {
					x := in.X + colIdx
					colIdx++
					prefabs, ok := legend[ch]
					if !ok {
						if ch != ' ' && ch != '.' {
							unknownChars[ch] = true
						}
						continue
					}
					p := util.Point{X: x, Y: y, Z: z}
					if !m.dmm.HasTile(p) {
						outOfBounds++
						continue
					}
					placePrefabs(m.dmm.GetTile(p), prefabs, in.ClearObjs)
				}
			}
			var extra []string
			if outOfBounds > 0 {
				extra = append(extra, fmt.Sprintf("%d template cell(s) were outside the map and skipped.", outOfBounds))
			}
			if len(unknownChars) > 0 {
				var chars []string
				for c := range unknownChars {
					chars = append(chars, fmt.Sprintf("%q", c))
				}
				extra = append(extra, "Characters without legend entries were left untouched: "+strings.Join(chars, " ")+".")
			}
			return editSummary(m, m.commit(), strings.Join(extra, " ")), nil
		})

	addTool(s, "remove", "Remove objects", "Remove instances of a type (and by default its subtypes) from a region. Removing a turf/area resets it to world.turf/world.area.", false,
		func(in removeIn) (*mcp.CallToolResult, error) {
			m, err := st.getMap(in.Map)
			if err != nil {
				return nil, err
			}
			if in.X == 0 && in.Y == 0 && in.X2 == 0 && in.Y2 == 0 && in.Index != nil {
				return nil, fmt.Errorf("x and y are required with index")
			}
			r, err := in.region(m.dmm)
			if err != nil {
				return nil, err
			}
			if in.Index != nil && r.Count() != 1 {
				return nil, fmt.Errorf("index can only be used with a single tile")
			}
			subtypes := in.Subtypes == nil || *in.Subtypes
			path := strings.TrimSpace(in.Path)
			removed := 0
			for _, p := range r.Points() {
				tile := m.dmm.GetTile(p)
				if in.Index != nil {
					instances := tile.Instances()
					if *in.Index < 0 || *in.Index >= len(instances) {
						return nil, fmt.Errorf("index %d is out of range: the tile has %d instance(s)", *in.Index, len(instances))
					}
					target := instances[*in.Index]
					if !matchPath(target.Prefab().Path(), path, subtypes) {
						return nil, fmt.Errorf("instance #%d is %s, not %s", *in.Index, target.Prefab().Path(), path)
					}
					removed += removeFromTile(tile, func(i *dmminstance.Instance) bool { return i.Id() == target.Id() })
					continue
				}
				removed += removeFromTile(tile, func(i *dmminstance.Instance) bool {
					return matchPath(i.Prefab().Path(), path, subtypes)
				})
			}
			return editSummary(m, m.commit(), fmt.Sprintf("%d instance(s) removed.", removed)), nil
		})

	addTool(s, "set_tile", "Set tile contents", "Replace the whole content of every tile in a region with the given instances.", false,
		func(in setTileIn) (*mcp.CallToolResult, error) {
			m, err := st.getMap(in.Map)
			if err != nil {
				return nil, err
			}
			if in.X == 0 && in.Y == 0 && in.X2 == 0 && in.Y2 == 0 {
				return nil, fmt.Errorf("x and y are required")
			}
			r, err := in.region(m.dmm)
			if err != nil {
				return nil, err
			}
			prefabs, err := st.makePrefabs(in.Instances)
			if err != nil {
				return nil, err
			}
			for _, p := range r.Points() {
				tile := m.dmm.GetTile(p)
				tile.InstancesSet(prefabs)
				tile.InstancesRegenerate()
			}
			return editSummary(m, m.commit(), ""), nil
		})

	addTool(s, "edit_vars", "Edit instance vars", "Set or unset map-edited vars on instances of a type within a region, or on one instance selected by index on a single tile.", false,
		func(in editVarsIn) (*mcp.CallToolResult, error) {
			m, err := st.getMap(in.Map)
			if err != nil {
				return nil, err
			}
			if len(in.Set) == 0 && len(in.Unset) == 0 {
				return nil, fmt.Errorf("nothing to do: pass set and/or unset")
			}
			r, err := in.region(m.dmm)
			if err != nil {
				return nil, err
			}
			if in.Index != nil && r.Count() != 1 {
				return nil, fmt.Errorf("index can only be used with a single tile")
			}
			path := strings.TrimSpace(in.Path)
			cache := map[uint64]*dmmprefab.Prefab{}
			edited := 0
			for _, p := range r.Points() {
				tile := m.dmm.GetTile(p)
				for idx, i := range tile.Instances() {
					if in.Index != nil && idx != *in.Index {
						continue
					}
					if !matchPath(i.Prefab().Path(), path, in.Subtypes) {
						if in.Index != nil {
							return nil, fmt.Errorf("instance #%d is %s, not %s", idx, i.Prefab().Path(), path)
						}
						continue
					}
					np, ok := cache[i.Prefab().Id()]
					if !ok {
						if np, err = st.withVars(i.Prefab(), in.Set, in.Unset); err != nil {
							return nil, err
						}
						cache[i.Prefab().Id()] = np
					}
					i.SetPrefab(np)
					edited++
				}
				if in.Index != nil && *in.Index >= len(tile.Instances()) {
					return nil, fmt.Errorf("index %d is out of range: the tile has %d instance(s)", *in.Index, len(tile.Instances()))
				}
			}
			return editSummary(m, m.commit(), fmt.Sprintf("%d instance(s) edited.", edited)), nil
		})

	addTool(s, "replace_type", "Replace type", "Replace every instance of one type with another type (optionally keeping map-edited vars) within a region or the whole z-level.", false,
		func(in replaceTypeIn) (*mcp.CallToolResult, error) {
			m, err := st.getMap(in.Map)
			if err != nil {
				return nil, err
			}
			r, err := in.region(m.dmm)
			if err != nil {
				return nil, err
			}
			base, err := st.makePrefab(InstanceSpec{Path: in.To, Vars: in.Vars})
			if err != nil {
				return nil, err
			}
			newObj := st.dme.Objects[base.Path()]
			from := strings.TrimSpace(in.From)
			cache := map[uint64]*dmmprefab.Prefab{}
			replaced := 0
			var dropped = map[string]bool{}
			for _, p := range r.Points() {
				tile := m.dmm.GetTile(p)
				for _, i := range tile.Instances() {
					if !matchPath(i.Prefab().Path(), from, in.Subtypes) {
						continue
					}
					np, ok := cache[i.Prefab().Id()]
					if !ok {
						np = base
						if in.KeepVars && i.Prefab().Vars().Len() > 0 {
							keep := map[string]string{}
							for _, name := range i.Prefab().Vars().Iterate() {
								if _, exists := in.Vars[name]; exists {
									continue
								}
								if _, ok := newObj.Vars.Value(name); !ok || newObj.Flags(name).ReadOnly() {
									dropped[name] = true
									continue
								}
								keep[name], _ = i.Prefab().Vars().Value(name)
							}
							if np, err = st.withVars(base, keep, nil); err != nil {
								return nil, err
							}
						}
						cache[i.Prefab().Id()] = np
					}
					i.SetPrefab(np)
					replaced++
				}
				if baseType(base.Path()) == "turf" || baseType(base.Path()) == "area" {
					dedupeBase(tile)
				}
			}
			extra := fmt.Sprintf("%d instance(s) replaced.", replaced)
			if len(dropped) > 0 {
				var names []string
				for n := range dropped {
					names = append(names, n)
				}
				extra += " Vars not valid for the new type were dropped: " + strings.Join(names, ", ") + "."
			}
			return editSummary(m, m.commit(), extra), nil
		})

	addTool(s, "copy_region", "Copy/move region", "Copy (or move) a rectangular region to another location, optionally from another open map. Only the chosen base types are transferred.", false,
		func(in copyRegionIn) (*mcp.CallToolResult, error) {
			dst, err := st.getMap(in.Map)
			if err != nil {
				return nil, err
			}
			src := dst
			if in.SrcMap != "" {
				if src, err = st.getMap(in.SrcMap); err != nil {
					return nil, err
				}
			}
			if in.Move && src != dst {
				return nil, fmt.Errorf("move works only within one map")
			}
			r, err := in.region(src.dmm)
			if err != nil {
				return nil, err
			}
			toZ := in.ToZ
			if toZ == 0 {
				toZ = r.Z
			}
			dr := Region{X1: in.ToX, Y1: in.ToY, X2: in.ToX + r.Width() - 1, Y2: in.ToY + r.Height() - 1, Z: toZ}
			if dr.X1 < 1 || dr.Y1 < 1 || dr.X2 > dst.dmm.MaxX || dr.Y2 > dst.dmm.MaxY || dr.Z < 1 || dr.Z > dst.dmm.MaxZ {
				return nil, fmt.Errorf("destination %s is out of bounds of %s (%dx%dx%d)", dr, dst.id, dst.dmm.MaxX, dst.dmm.MaxY, dst.dmm.MaxZ)
			}
			types, err := parseTypes(in.Types)
			if err != nil {
				return nil, err
			}
			// Snapshot the source first: regions may overlap.
			buffer := make(map[util.Point]dmmdata.Prefabs, r.Count())
			for _, p := range r.Points() {
				buffer[p] = src.dmm.GetTile(p).Instances().Prefabs()
			}
			if in.Move {
				for _, p := range r.Points() {
					tile := src.dmm.GetTile(p)
					removeFromTile(tile, func(i *dmminstance.Instance) bool { return types[baseType(i.Prefab().Path())] })
					tile.InstancesRegenerate()
				}
			}
			for p, prefabs := range buffer {
				d := util.Point{X: p.X - r.X1 + dr.X1, Y: p.Y - r.Y1 + dr.Y1, Z: dr.Z}
				tile := dst.dmm.GetTile(d)
				removeFromTile(tile, func(i *dmminstance.Instance) bool { return types[baseType(i.Prefab().Path())] })
				var toPlace dmmdata.Prefabs
				for _, pf := range prefabs {
					if types[baseType(pf.Path())] {
						toPlace = append(toPlace, pf)
					}
				}
				placePrefabs(tile, toPlace, false)
			}
			return editSummary(dst, dst.commit(), fmt.Sprintf("Copied %s to %s.", r, dr)), nil
		})

	addTool(s, "resize_map", "Resize map", "Change the map size. New tiles get world.turf and world.area; tiles outside the new bounds are dropped. Not undoable.", false,
		func(in resizeIn) (*mcp.CallToolResult, error) {
			m, err := st.getMap(in.Map)
			if err != nil {
				return nil, err
			}
			levels := in.Levels
			if levels == 0 {
				levels = m.dmm.MaxZ
			}
			if in.Width < 1 || in.Height < 1 || levels < 1 {
				return nil, fmt.Errorf("width, height and levels must be positive")
			}
			if in.Width*in.Height*levels > 255*255*30 {
				return nil, fmt.Errorf("map is too big")
			}
			m.dmm.SetMapSize(in.Width, in.Height, levels)
			// The snapshot history can't survive size changes.
			m.snap = dmmsnap.New(m.dmm)
			m.stateId, m.maxStateId = 0, 0
			m.savedStateId = -1
			return textResult(fmt.Sprintf("Map %s resized to %dx%dx%d. Undo history was reset.", m.id, in.Width, in.Height, levels)), nil
		})

	addTool(s, "undo", "Undo", "Undo the last edit(s) of a map.", false,
		func(in undoIn) (*mcp.CallToolResult, error) {
			m, err := st.getMap(in.Map)
			if err != nil {
				return nil, err
			}
			steps := max(in.Steps, 1)
			target := max(m.stateId-steps, 0)
			if target == m.stateId {
				return textResult("Nothing to undo."), nil
			}
			m.snap.GoTo(target)
			m.stateId = target
			return textResult(fmt.Sprintf("Undone to step %d (redo available up to %d).", m.stateId, m.maxStateId)), nil
		})

	addTool(s, "redo", "Redo", "Redo previously undone edit(s) of a map.", false,
		func(in undoIn) (*mcp.CallToolResult, error) {
			m, err := st.getMap(in.Map)
			if err != nil {
				return nil, err
			}
			steps := max(in.Steps, 1)
			target := min(m.stateId+steps, m.maxStateId)
			if target == m.stateId {
				return textResult("Nothing to redo."), nil
			}
			m.snap.GoTo(target)
			m.stateId = target
			return textResult(fmt.Sprintf("Redone to step %d (max %d).", m.stateId, m.maxStateId)), nil
		})
}

// dedupeBase keeps only the last turf and the last area of the tile.
func dedupeBase(tile *dmmap.Tile) {
	var lastTurf, lastArea uint64
	for _, i := range tile.Instances() {
		switch baseType(i.Prefab().Path()) {
		case "turf":
			lastTurf = i.Id()
		case "area":
			lastArea = i.Id()
		}
	}
	removeFromTile(tile, func(i *dmminstance.Instance) bool {
		switch baseType(i.Prefab().Path()) {
		case "turf":
			return i.Id() != lastTurf
		case "area":
			return i.Id() != lastArea
		}
		return false
	})
}

func matchPath(path, filter string, subtypes bool) bool {
	if subtypes {
		return isSubtype(path, filter)
	}
	return path == strings.TrimRight(filter, "/")
}

func parseTypes(types []string) (map[string]bool, error) {
	res := map[string]bool{}
	if len(types) == 0 {
		types = []string{"area", "turf", "obj", "mob"}
	}
	for _, t := range types {
		t = strings.Trim(strings.ToLower(strings.TrimSpace(t)), "/")
		switch t {
		case "area", "turf", "obj", "mob":
			res[t] = true
		default:
			return nil, fmt.Errorf("unknown base type %q: use area, turf, obj or mob", t)
		}
	}
	return res, nil
}
