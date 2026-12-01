package mcpserver

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"sdmm/internal/dmapi/dm"
	"sdmm/internal/dmapi/dmenv"
	"sdmm/internal/dmapi/dmicon"
	"sdmm/internal/dmapi/dmmap"
	"sdmm/internal/dmapi/dmmap/dmmdata"
	"sdmm/internal/dmapi/dmmap/dmmdata/dmmprefab"
	"sdmm/internal/dmapi/dmmsnap"
	"sdmm/internal/dmapi/dmvars"
	"sdmm/internal/util"

	"github.com/rs/zerolog/log"
)

// state holds the loaded environment and all opened maps.
// StrongDMM keeps prefabs and icons in global caches bound to a single environment,
// so only one environment can be loaded at a time.
type state struct {
	backupDir string

	dme  *dmenv.Dme
	maps map[string]*openMap
	// order of map ids by opening time
	mapOrder []string
	nextId   int
}

type openMap struct {
	id    string
	dmm   *dmmap.Dmm
	snap  *dmmsnap.DmmSnap
	isTgm bool

	// Undo/redo bookkeeping for the snapshot.
	stateId    int
	maxStateId int
	// stateId which corresponds to the file on disk; -1 when unreachable via undo/redo.
	savedStateId int
	// Copy of the map as it was at the moment of the last open/save. Used for diffs.
	saved *dmmap.Dmm

	// Types found in the map file, but missing in the environment. They are discarded on save.
	unknownTypes map[string]int
}

func newState(backupDir string) *state {
	return &state{backupDir: backupDir, maps: make(map[string]*openMap)}
}

func (m *openMap) dirty() bool {
	return m.stateId != m.savedStateId
}

// commit records the current changes as one undoable step. Returns the count of changed tiles.
func (m *openMap) commit() int {
	stateId, tiles := m.snap.Commit()
	if len(tiles) == 0 {
		return 0
	}
	if m.savedStateId > m.stateId { // the saved state was dropped from the redo history
		m.savedStateId = -1
	}
	m.stateId = stateId
	m.maxStateId = stateId
	return len(tiles)
}

func (st *state) requireEnv() (*dmenv.Dme, error) {
	if st.dme == nil {
		return nil, fmt.Errorf("no environment loaded: call load_environment with a .dme file or open_map with a .dmm inside a codebase")
	}
	return st.dme, nil
}

func (st *state) loadEnvironment(path string) (*dmenv.Dme, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if filepath.Ext(path) != ".dme" {
		return nil, fmt.Errorf("not a .dme file: %s", path)
	}
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}

	for _, m := range st.maps {
		if m.dirty() {
			return nil, fmt.Errorf("map %s (%s) has unsaved changes: save or close it (close_map with discard=true) before loading another environment", m.id, m.dmm.Path.Readable)
		}
	}

	log.Printf("parsing environment: [%s]...", path)
	start := time.Now()
	dme, err := dmenv.New(path)
	if err != nil {
		return nil, fmt.Errorf("unable to parse environment: %w", err)
	}
	log.Printf("environment parsed in [%d] ms", time.Since(start).Milliseconds())

	st.freeEnvironment()

	st.dme = dme
	dmicon.Cache.SetRootDirPath(dme.RootDir)
	dmmap.Init(dme)
	runtime.GC()

	return dme, nil
}

func (st *state) freeEnvironment() {
	st.maps = make(map[string]*openMap)
	st.mapOrder = nil
	dmicon.Cache.Free()
	dmmap.PrefabStorage.Free() // also initializes internal storage maps
	dmmap.Free()
	st.dme = nil
}

// findEnvironmentFile goes through all parents of the path and looks for a ".dme" file.
func findEnvironmentFile(path string) (string, error) {
	for {
		dir := filepath.Dir(path)
		if dir == path {
			return "", fmt.Errorf("unable to find a .dme file in parent directories")
		}
		entries, err := os.ReadDir(dir)
		if err == nil {
			for _, e := range entries {
				if !e.IsDir() && filepath.Ext(e.Name()) == ".dme" {
					return filepath.Join(dir, e.Name()), nil
				}
			}
		}
		path = dir
	}
}

func (st *state) openMap(path string) (*openMap, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if filepath.Ext(path) != ".dmm" {
		return nil, fmt.Errorf("not a .dmm file: %s", path)
	}

	for _, m := range st.maps {
		if strings.EqualFold(m.dmm.Path.Absolute, path) {
			return m, nil
		}
	}

	if st.dme == nil {
		dmePath, err := findEnvironmentFile(path)
		if err != nil {
			return nil, fmt.Errorf("no environment loaded and %w; call load_environment first", err)
		}
		if _, err := st.loadEnvironment(dmePath); err != nil {
			return nil, err
		}
	}

	data, err := dmmdata.New(path)
	if err != nil {
		return nil, fmt.Errorf("unable to parse map: %w", err)
	}

	backup, err := st.backupMap(path)
	if err != nil {
		return nil, err
	}

	dmm, unknownPrefabs := dmmap.New(st.dme, data, backup)

	unknownTypes := make(map[string]int)
	if len(unknownPrefabs) > 0 {
		// Count every occurrence of unknown types on the map.
		for _, key := range data.Grid {
			for _, p := range data.Dictionary[key] {
				if _, ok := unknownPrefabs[p.Path()]; ok {
					unknownTypes[p.Path()]++
				}
			}
		}
	}

	// Ensure every tile has a turf and an area, like the editor does on edit.
	st.nextId++
	m := &openMap{
		id:           fmt.Sprintf("m%d", st.nextId),
		dmm:          dmm,
		snap:         dmmsnap.New(dmm),
		isTgm:        data.IsTgm,
		unknownTypes: unknownTypes,
	}
	saved := dmm.Copy()
	m.saved = &saved

	st.maps[m.id] = m
	st.mapOrder = append(st.mapOrder, m.id)
	return m, nil
}

func (st *state) backupMap(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("unable to read map to backup: %w", err)
	}
	envName := "none"
	if st.dme != nil {
		envName = st.dme.Name
	}
	dst := filepath.Join(st.backupDir, envName, filepath.Base(path), time.Now().Format(util.TimeFormat)+fmt.Sprintf(" %d.dmm", time.Now().UnixNano()%1000000))
	_ = os.MkdirAll(filepath.Dir(dst), os.ModePerm)
	if err = os.WriteFile(dst, data, os.ModePerm); err != nil {
		return "", fmt.Errorf("unable to write map backup: %w", err)
	}
	return dst, nil
}

func (st *state) closeMap(id string) {
	delete(st.maps, id)
	for i, mid := range st.mapOrder {
		if mid == id {
			st.mapOrder = append(st.mapOrder[:i], st.mapOrder[i+1:]...)
			break
		}
	}
}

// getMap resolves a map by its id or path. Empty ref resolves to the only opened map.
func (st *state) getMap(ref string) (*openMap, error) {
	if ref == "" {
		switch len(st.maps) {
		case 0:
			return nil, fmt.Errorf("no maps are open: use open_map or create_map")
		case 1:
			return st.maps[st.mapOrder[0]], nil
		default:
			return nil, fmt.Errorf("several maps are open (%s): pass the \"map\" argument", strings.Join(st.mapOrder, ", "))
		}
	}
	if m, ok := st.maps[ref]; ok {
		return m, nil
	}
	abs, _ := filepath.Abs(ref)
	for _, id := range st.mapOrder {
		m := st.maps[id]
		if strings.EqualFold(m.dmm.Path.Absolute, abs) || strings.EqualFold(m.dmm.Path.Readable, ref) || m.dmm.Name == ref {
			return m, nil
		}
	}
	return nil, fmt.Errorf("map %q is not open (open maps: %s)", ref, strings.Join(st.mapOrder, ", "))
}

// InstanceSpec describes an object to put on the map.
type InstanceSpec struct {
	Path string            `json:"path" jsonschema:"type path, e.g. /obj/machinery/door/airlock"`
	Vars map[string]string `json:"vars,omitempty" jsonschema:"map-edited vars as raw DM literals, e.g. {\"dir\": \"4\", \"name\": \"\\\"Bar\\\"\"}"`
}

// makePrefab creates (or reuses) a prefab for the provided spec, validating the type, var names and values.
func (st *state) makePrefab(spec InstanceSpec) (*dmmprefab.Prefab, error) {
	dme, err := st.requireEnv()
	if err != nil {
		return nil, err
	}
	path := strings.TrimSpace(spec.Path)
	obj, ok := dme.Objects[path]
	if !ok {
		return nil, fmt.Errorf("unknown type %q%s", path, st.suggestTypes(path))
	}
	if !isAtomPath(path) {
		return nil, fmt.Errorf("type %q can't be placed on a map: only /area, /turf, /obj and /mob subtypes can", path)
	}

	names := make([]string, 0, len(spec.Vars))
	for name := range spec.Vars {
		names = append(names, name)
	}
	sort.Strings(names)

	vars := dmvars.FromParent(obj.Vars)
	for _, name := range names {
		value := strings.TrimSpace(spec.Vars[name])
		if err := st.checkVar(obj, name, value); err != nil {
			return nil, err
		}
		vars = dmvars.Set(vars, name, value)
	}
	return dmmap.PrefabStorage.Get(path, vars), nil
}

// withVars returns a prefab with modified vars.
func (st *state) withVars(prefab *dmmprefab.Prefab, set map[string]string, unset []string) (*dmmprefab.Prefab, error) {
	obj, ok := st.dme.Objects[prefab.Path()]
	if !ok {
		return nil, fmt.Errorf("unknown type %q", prefab.Path())
	}
	vars := prefab.Vars()
	for _, name := range unset {
		vars = dmvars.Delete(vars, name)
	}
	names := make([]string, 0, len(set))
	for name := range set {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		value := strings.TrimSpace(set[name])
		if err := st.checkVar(obj, name, value); err != nil {
			return nil, err
		}
		vars = dmvars.Set(vars, name, value)
	}
	if !vars.HasParent() {
		vars.LinkParent(obj.Vars)
	}
	return dmmap.PrefabStorage.Get(prefab.Path(), vars), nil
}

func (st *state) checkVar(obj *dmenv.Object, name, value string) error {
	if _, ok := obj.Vars.Value(name); !ok {
		return fmt.Errorf("type %s has no var %q", obj.Path, name)
	}
	if flags := obj.Flags(name); flags.ReadOnly() {
		return fmt.Errorf("var %q of %s is const/static and can't be map-edited", name, obj.Path)
	}
	if msg := st.checkValue(value); msg != "" {
		return fmt.Errorf("var %s = %s: %s", name, value, msg)
	}
	return nil
}

var (
	numberRe   = regexp.MustCompile(`^[-+]?(\d+\.?\d*|\.\d+)([eE][-+]?\d+)?$`)
	callExprRe = regexp.MustCompile(`^(list|newlist|icon|matrix|rgb|sound|file)\(`)
)

// checkValue validates a raw DM literal used in a map file. Returns an empty string when the value is fine.
func (st *state) checkValue(value string) string {
	v := value
	switch {
	case v == "":
		return "empty value: use null for no value"
	case v == "null":
		return ""
	case numberRe.MatchString(v):
		return ""
	case strings.HasPrefix(v, "{\"") && strings.HasSuffix(v, "\"}") && len(v) >= 4:
		return ""
	case strings.HasPrefix(v, "\""):
		if len(v) < 2 || !strings.HasSuffix(v, "\"") || strings.HasSuffix(v, "\\\"") && !strings.HasSuffix(v, "\\\\\"") {
			return "unterminated string literal"
		}
		inner := v[1 : len(v)-1]
		for i := 0; i < len(inner); i++ {
			if inner[i] == '\\' {
				i++
				continue
			}
			if inner[i] == '"' {
				return "unescaped double quote inside a string (use \\\")"
			}
		}
		return ""
	case strings.HasPrefix(v, "'"):
		if len(v) < 2 || !strings.HasSuffix(v, "'") {
			return "unterminated file literal"
		}
		return ""
	case strings.HasPrefix(v, "/"):
		if st.dme != nil {
			if _, ok := st.dme.Objects[v]; !ok && !strings.HasPrefix(v, "/proc/") && !strings.Contains(v, "/proc/") && !strings.Contains(v, "/verb/") {
				return "unknown type path"
			}
		}
		return ""
	case callExprRe.MatchString(v):
		depth := 0
		inStr := false
		for i := 0; i < len(v); i++ {
			c := v[i]
			if inStr {
				if c == '\\' {
					i++
				} else if c == '"' {
					inStr = false
				}
				continue
			}
			switch c {
			case '"':
				inStr = true
			case '(':
				depth++
			case ')':
				depth--
			}
		}
		if depth != 0 || inStr || !strings.HasSuffix(v, ")") {
			return "unbalanced parentheses or quotes"
		}
		return ""
	}
	return "not a valid DM literal. Strings must be double-quoted (\"text\"), icons single-quoted ('icons/x.dmi'), types written as /paths, numbers bare; #defines (e.g. NORTH) aren't available in maps, use their numeric values"
}

func isAtomPath(path string) bool {
	return dm.IsPath(path, "/area") || dm.IsPath(path, "/turf") || dm.IsPath(path, "/obj") || dm.IsPath(path, "/mob")
}

func (st *state) suggestTypes(path string) string {
	if st.dme == nil {
		return ""
	}
	last := strings.ToLower(dm.PathLast(strings.TrimRight(path, "/")))
	if last == "" {
		return ""
	}
	var found []string
	for p := range st.dme.Objects {
		if strings.EqualFold(dm.PathLast(p), last) {
			found = append(found, p)
		}
	}
	if len(found) == 0 {
		for p := range st.dme.Objects {
			if strings.Contains(strings.ToLower(dm.PathLast(p)), last) {
				found = append(found, p)
			}
		}
	}
	if len(found) == 0 {
		// Typos: last path segment within a small edit distance.
		maxDist := 1 + len(last)/5
		for p := range st.dme.Objects {
			if levenshtein(strings.ToLower(dm.PathLast(p)), last) <= maxDist {
				found = append(found, p)
			}
		}
	}
	if len(found) == 0 {
		return " (use search_types to find types)"
	}
	sort.Slice(found, func(i, j int) bool {
		return len(found[i]) < len(found[j]) || len(found[i]) == len(found[j]) && found[i] < found[j]
	})
	if len(found) > 8 {
		found = found[:8]
	}
	return "; did you mean: " + strings.Join(found, ", ")
}

// baseType returns "area", "turf", "obj", "mob" or "" for the path.
func baseType(path string) string {
	switch {
	case dm.IsPath(path, "/area"):
		return "area"
	case dm.IsPath(path, "/turf"):
		return "turf"
	case dm.IsPath(path, "/obj"):
		return "obj"
	case dm.IsPath(path, "/mob"):
		return "mob"
	}
	return ""
}

// isSubtype returns true if path equals parent or is its subtype. Unlike dm.IsPath it respects path segments.
func isSubtype(path, parent string) bool {
	parent = strings.TrimRight(parent, "/")
	return path == parent || strings.HasPrefix(path, parent+"/")
}

// Region is an inclusive rectangle of tiles on one z-level.
type Region struct {
	X1, Y1, X2, Y2, Z int
}

func (r Region) Width() int  { return r.X2 - r.X1 + 1 }
func (r Region) Height() int { return r.Y2 - r.Y1 + 1 }
func (r Region) Count() int  { return r.Width() * r.Height() }
func (r Region) Contains(p util.Point) bool {
	return p.Z == r.Z && p.X >= r.X1 && p.X <= r.X2 && p.Y >= r.Y1 && p.Y <= r.Y2
}
func (r Region) String() string {
	return fmt.Sprintf("(%d,%d)-(%d,%d) z=%d", r.X1, r.Y1, r.X2, r.Y2, r.Z)
}

// Points iterates the region from north-west to south-east.
func (r Region) Points() []util.Point {
	pts := make([]util.Point, 0, r.Count())
	for y := r.Y2; y >= r.Y1; y-- {
		for x := r.X1; x <= r.X2; x++ {
			pts = append(pts, util.Point{X: x, Y: y, Z: r.Z})
		}
	}
	return pts
}

// RegionArgs is embedded into tool inputs which work with a tile area.
type RegionArgs struct {
	X  int `json:"x,omitempty" jsonschema:"x of the first corner (1-based). Omit x/y/x2/y2 to cover the whole z-level"`
	Y  int `json:"y,omitempty" jsonschema:"y of the first corner (1-based, y=1 is south); default 1"`
	Z  int `json:"z,omitempty" jsonschema:"z-level; default 1"`
	X2 int `json:"x2,omitempty" jsonschema:"x of the opposite corner (inclusive); default x (or map width if x is omitted too)"`
	Y2 int `json:"y2,omitempty" jsonschema:"y of the opposite corner (inclusive); default y (or map height if y is omitted too)"`
}

// region resolves region arguments; omitted coordinates cover the whole level.
func (a RegionArgs) region(dmm *dmmap.Dmm) (Region, error) {
	r := Region{X1: a.X, Y1: a.Y, X2: a.X2, Y2: a.Y2, Z: a.Z}
	if r.Z == 0 {
		r.Z = 1
	}
	if r.X1 == 0 && r.X2 == 0 {
		r.X1, r.X2 = 1, dmm.MaxX
	}
	if r.Y1 == 0 && r.Y2 == 0 {
		r.Y1, r.Y2 = 1, dmm.MaxY
	}
	if r.X1 == 0 {
		r.X1 = r.X2
	}
	if r.Y1 == 0 {
		r.Y1 = r.Y2
	}
	if r.X2 == 0 {
		r.X2 = r.X1
	}
	if r.Y2 == 0 {
		r.Y2 = r.Y1
	}
	if r.X1 > r.X2 {
		r.X1, r.X2 = r.X2, r.X1
	}
	if r.Y1 > r.Y2 {
		r.Y1, r.Y2 = r.Y2, r.Y1
	}
	if r.Z < 1 || r.Z > dmm.MaxZ {
		return r, fmt.Errorf("z=%d is out of bounds: the map has %d z-level(s)", r.Z, dmm.MaxZ)
	}
	if r.X1 < 1 || r.Y1 < 1 || r.X2 > dmm.MaxX || r.Y2 > dmm.MaxY {
		return r, fmt.Errorf("region %s is out of bounds: the map is %dx%d", r, dmm.MaxX, dmm.MaxY)
	}
	return r, nil
}

func pointArgs(dmm *dmmap.Dmm, x, y, z int) (util.Point, error) {
	if z == 0 {
		z = 1
	}
	p := util.Point{X: x, Y: y, Z: z}
	if !dmm.HasTile(p) {
		return p, fmt.Errorf("tile (%d,%d,%d) is out of bounds: the map is %dx%dx%d", x, y, z, dmm.MaxX, dmm.MaxY, dmm.MaxZ)
	}
	return p, nil
}

func levenshtein(a, b string) int {
	if a == b {
		return 0
	}
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}
