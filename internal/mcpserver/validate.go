package mcpserver

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"sdmm/internal/dmapi/dmicon"
	"sdmm/internal/dmapi/dmmap"
	"sdmm/internal/dmapi/dmmap/dmmdata"
	"sdmm/internal/dmapi/dmmap/dmmdata/dmmprefab"
	"sdmm/internal/dmapi/dmmsave"
	"sdmm/internal/util"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type severity string

const (
	sevError   severity = "error"
	sevWarning severity = "warning"
	sevInfo    severity = "info"
)

type issue struct {
	Severity severity `json:"severity"`
	Code     string   `json:"code"`
	Message  string   `json:"message"`
	Count    int      `json:"count"`
	Tiles    []string `json:"tiles,omitempty"`
}

type validationReport struct {
	Map      string   `json:"map"`
	Errors   int      `json:"errors"`
	Warnings int      `json:"warnings"`
	Infos    int      `json:"infos"`
	Issues   []*issue `json:"issues"`

	byKey map[string]*issue
}

type validateOpts struct {
	Region    *Region
	Roundtrip bool
	Lint      bool
}

const maxIssueTiles = 10

func (r *validationReport) add(sev severity, code, msg string, p *util.Point) {
	key := code + "\x00" + msg
	is, ok := r.byKey[key]
	if !ok {
		is = &issue{Severity: sev, Code: code, Message: msg}
		r.byKey[key] = is
		r.Issues = append(r.Issues, is)
	}
	is.Count++
	if p != nil && len(is.Tiles) < maxIssueTiles {
		is.Tiles = append(is.Tiles, fmt.Sprintf("%d,%d,%d", p.X, p.Y, p.Z))
	}
}

func (r *validationReport) finish() {
	order := map[severity]int{sevError: 0, sevWarning: 1, sevInfo: 2}
	sort.SliceStable(r.Issues, func(i, j int) bool {
		a, b := r.Issues[i], r.Issues[j]
		if order[a.Severity] != order[b.Severity] {
			return order[a.Severity] < order[b.Severity]
		}
		return a.Count > b.Count
	})
	for _, is := range r.Issues {
		switch is.Severity {
		case sevError:
			r.Errors += is.Count
		case sevWarning:
			r.Warnings += is.Count
		default:
			r.Infos += is.Count
		}
	}
}

func (r *validationReport) text(limit int) string {
	var sb strings.Builder
	n := 0
	for _, is := range r.Issues {
		if limit > 0 && n >= limit {
			fmt.Fprintf(&sb, "... and %d more issue kind(s)\n", len(r.Issues)-n)
			break
		}
		fmt.Fprintf(&sb, "[%s] %s: %s (x%d)", is.Severity, is.Code, is.Message, is.Count)
		if len(is.Tiles) > 0 {
			fmt.Fprintf(&sb, " at %s", strings.Join(is.Tiles, " "))
		}
		sb.WriteString("\n")
		n++
	}
	return sb.String()
}

// validate checks the map for problems which break loading/saving or are likely mistakes.
func (st *state) validate(m *openMap, opts validateOpts) *validationReport {
	rep := &validationReport{Map: m.id, byKey: map[string]*issue{}, Issues: []*issue{}}
	dme := st.dme

	for path, count := range m.unknownTypes {
		rep.add(sevError, "unknown_type", fmt.Sprintf("%s is not defined in the environment and will be dropped on save", path), nil)
		rep.Issues[len(rep.Issues)-1].Count = count
	}

	type msg struct {
		sev        severity
		code, text string
	}
	prefabProblems := map[uint64][]msg{}

	checkPrefab := func(p *dmmprefab.Prefab) []msg {
		if res, ok := prefabProblems[p.Id()]; ok {
			return res
		}
		var res []msg
		obj, ok := dme.Objects[p.Path()]
		if !ok {
			res = append(res, msg{sevError, "unknown_type", p.Path() + " is not defined in the environment"})
			prefabProblems[p.Id()] = res
			return res
		}
		for _, name := range p.Vars().Iterate() {
			value, _ := p.Vars().Value(name)
			if _, ok := obj.Vars.Value(name); !ok {
				res = append(res, msg{sevError, "undefined_var", fmt.Sprintf("%s has no var %q", p.Path(), name)})
				continue
			}
			flags := obj.Flags(name)
			if flags.ReadOnly() {
				res = append(res, msg{sevError, "readonly_var", fmt.Sprintf("%s: var %q is const/static and can't be map-edited", p.Path(), name)})
			} else if flags.Tmp {
				res = append(res, msg{sevWarning, "tmp_var", fmt.Sprintf("%s: var %q is tmp", p.Path(), name)})
			}
			if problem := st.checkValue(value); problem != "" {
				res = append(res, msg{sevError, "invalid_value", fmt.Sprintf("%s: %s = %s: %s", p.Path(), name, value, problem)})
			}
		}
		// Icons. A missing sprite coming from the type itself is a code issue, so it's only reported as info.
		icon, _ := p.Vars().Text("icon")
		state, _ := p.Vars().Text("icon_state")
		spriteSev := sevInfo
		for _, name := range p.Vars().Iterate() {
			if name == "icon" || name == "icon_state" {
				spriteSev = sevWarning
			}
		}
		if icon != "" {
			if _, err := os.Stat(filepath.Join(dme.RootDir, icon)); err != nil {
				res = append(res, msg{spriteSev, "missing_icon", fmt.Sprintf("%s: icon file '%s' not found", p.Path(), icon)})
			} else if dmi, err := dmicon.Cache.Get(icon); err != nil || dmi == nil {
				res = append(res, msg{spriteSev, "bad_icon", fmt.Sprintf("%s: icon '%s' can't be loaded", p.Path(), icon)})
			} else if _, ok := dmi.States[state]; !ok {
				res = append(res, msg{spriteSev, "missing_icon_state", fmt.Sprintf("%s: icon_state %q not found in '%s'", p.Path(), state, icon)})
			}
		}
		prefabProblems[p.Id()] = res
		return res
	}

	var regions []Region
	if opts.Region != nil {
		regions = []Region{*opts.Region}
	} else {
		for z := 1; z <= m.dmm.MaxZ; z++ {
			regions = append(regions, Region{1, 1, m.dmm.MaxX, m.dmm.MaxY, z})
		}
	}

	baseTurf, baseArea := "", ""
	if dmmap.BaseTurf != nil {
		baseTurf = dmmap.BaseTurf.Path()
	}
	if dmmap.BaseArea != nil {
		baseArea = dmmap.BaseArea.Path()
	}

	for _, r := range regions {
		for _, p := range r.Points() {
			p := p
			tile := m.dmm.GetTile(p)
			var turfs, areas int
			var turfDense bool
			var turfPath, areaPath string
			dense := 0
			seen := map[uint64]int{}
			for _, i := range tile.Instances() {
				pf := i.Prefab()
				for _, problem := range checkPrefab(pf) {
					rep.add(problem.sev, problem.code, problem.text, &p)
				}
				isDense := isTrue(pf.Vars().ValueV("density", "0"))
				switch baseType(pf.Path()) {
				case "turf":
					turfs++
					turfPath = pf.Path()
					turfDense = isDense
				case "area":
					areas++
					areaPath = pf.Path()
				case "obj", "mob":
					if isDense {
						dense++
					}
					seen[pf.Id()]++
					if seen[pf.Id()] == 2 {
						rep.add(sevWarning, "duplicate_stack", fmt.Sprintf("identical %s stacked on one tile", pf.Path()), &p)
					}
				}
			}
			if turfs == 0 {
				rep.add(sevError, "missing_turf", "tile has no turf", &p)
			} else if turfs > 1 {
				rep.add(sevWarning, "multiple_turfs", "tile has more than one turf (BYOND keeps only the top one, lower ones become underlays)", &p)
			}
			if areas == 0 {
				rep.add(sevError, "missing_area", "tile has no area", &p)
			} else if areas > 1 {
				rep.add(sevError, "multiple_areas", "tile has more than one area", &p)
			}
			if opts.Lint {
				if turfDense && dense > 0 {
					rep.add(sevInfo, "dense_on_dense_turf", fmt.Sprintf("dense object(s) on dense turf %s", turfPath), &p)
				} else if dense > 1 {
					rep.add(sevInfo, "dense_stack", "more than one dense object on a tile (fine for directional windows/railings)", &p)
				}
				if areaPath == baseArea && turfPath != baseTurf && baseArea != "" {
					rep.add(sevInfo, "default_area", fmt.Sprintf("built tile (%s) is in the default area %s", turfPath, baseArea), &p)
				}
			}
		}
	}

	if opts.Roundtrip {
		st.roundtrip(m, rep)
	}

	rep.finish()
	return rep
}

func isTrue(v string) bool {
	v = strings.TrimSpace(v)
	return v != "0" && v != "null" && v != "" && v != "FALSE"
}

// roundtrip saves the map into a temporary file, parses it back and compares contents.
func (st *state) roundtrip(m *openMap, rep *validationReport) {
	tmp, err := os.CreateTemp("", "sdmm-mcp-roundtrip-*.dmm")
	if err != nil {
		rep.add(sevWarning, "roundtrip_skipped", "unable to create a temp file: "+err.Error(), nil)
		return
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tmpPath)

	if err := dmmsave.SaveE(st.dme, m.dmm, tmpPath, dmmsave.Config{}); err != nil {
		rep.add(sevError, "save_failed", "the map can't be serialized: "+err.Error(), nil)
		return
	}
	data, err := dmmdata.New(tmpPath)
	if err != nil {
		rep.add(sevError, "reparse_failed", "the saved map can't be parsed back: "+err.Error(), nil)
		return
	}
	if data.MaxX != m.dmm.MaxX || data.MaxY != m.dmm.MaxY || data.MaxZ != m.dmm.MaxZ {
		rep.add(sevError, "roundtrip_mismatch", fmt.Sprintf("saved map size %dx%dx%d differs from %dx%dx%d", data.MaxX, data.MaxY, data.MaxZ, m.dmm.MaxX, m.dmm.MaxY, m.dmm.MaxZ), nil)
		return
	}
	mismatches := 0
	for _, t := range m.dmm.Tiles {
		want := t.Instances().Sorted().Prefabs()
		got := data.Dictionary[data.Grid[t.Coord]]
		if len(want) != len(got) {
			mismatches++
			if mismatches <= 1 {
				rep.add(sevError, "roundtrip_mismatch", "tile content changes after save/load", &t.Coord)
			}
			continue
		}
		for idx := range want {
			if want[idx].Path() != got[idx].Path() || varsString(want[idx]) != varsString(got[idx]) {
				mismatches++
				rep.add(sevError, "roundtrip_mismatch", "tile content changes after save/load", &t.Coord)
				break
			}
		}
	}
}

type validateIn struct {
	Map string `json:"map,omitempty" jsonschema:"map id or path; optional when one map is open"`
	RegionArgs
	WholeMap  *bool `json:"whole_map,omitempty" jsonschema:"validate every z-level (default true unless a region is given)"`
	Roundtrip *bool `json:"roundtrip,omitempty" jsonschema:"serialize to a temp file and parse it back to prove the map saves correctly (default true)"`
	Lint      *bool `json:"lint,omitempty" jsonschema:"include heuristic info checks: dense stacking, built tiles in the default area (default true)"`
	Limit     int   `json:"limit,omitempty" jsonschema:"max issue kinds to list; default 100"`
}

func (s *Server) registerValidateTools() {
	st := s.st
	addTool(s, "validate_map", "Validate map", "Check a map for problems: unknown types, undefined/read-only/tmp vars, invalid DM literals, missing icons/icon_states, tiles without (or with several) turfs/areas, duplicate stacked objects, save/load round-trip, plus lint hints. Errors block save_map.", true,
		func(in validateIn) (*mcp.CallToolResult, error) {
			m, err := st.getMap(in.Map)
			if err != nil {
				return nil, err
			}
			opts := validateOpts{Roundtrip: in.Roundtrip == nil || *in.Roundtrip, Lint: in.Lint == nil || *in.Lint}
			hasRegion := in.X != 0 || in.Y != 0 || in.X2 != 0 || in.Y2 != 0 || in.Z != 0
			if hasRegion && (in.WholeMap == nil || !*in.WholeMap) {
				r, err := in.region(m.dmm)
				if err != nil {
					return nil, err
				}
				opts.Region = &r
			}
			rep := st.validate(m, opts)
			limit := in.Limit
			if limit <= 0 {
				limit = 100
			}
			status := "OK: no errors"
			if rep.Errors > 0 {
				status = "FAILED: fix errors before saving"
			}
			head := fmt.Sprintf("%s. %d error(s), %d warning(s), %d info(s).\n", status, rep.Errors, rep.Warnings, rep.Infos)
			return textResult(head + rep.text(limit)), nil
		})
}
