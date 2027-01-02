package storage

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	workspaceMetaDir  = ".incipit"
	workspaceMetaFile = "workspace.toml"
	workspaceMetaVer  = 1
)

// WorkspaceMeta holds portable workspace organization metadata that a plain
// folder tree on disk cannot represent directly: smart folder queries, custom
// folder/sheet ordering, pins, icons, colors, and trash metadata.
type WorkspaceMeta struct {
	Version      int
	SmartFolders []SmartFolderMeta
	Folders      []FolderMeta
	Sheets       []SheetMeta
	Trash        []TrashMeta
}

// displayMeta holds the shared sidebar presentation fields embedded by
// SmartFolderMeta, FolderMeta, and TrashMeta.
type displayMeta struct {
	Icon     string
	Color    uint8
	Position int
	Pinned   bool
	Listed   bool
}

// SmartFolderMeta describes a query-backed smart folder.
type SmartFolderMeta struct {
	ID     int64
	Parent int64
	Name   string
	Query  string
	displayMeta
}

// FolderMeta describes presentation and ordering overrides for a real folder.
type FolderMeta struct {
	Path string
	ID   int64
	displayMeta
}

// SheetMeta describes ordering, pin state, and stable key for a sheet file.
type SheetMeta struct {
	Path     string
	ID       int64
	Position int
	Pinned   bool
}

// TrashMeta records original location and deletion timestamp for an item in .trash/.
type TrashMeta struct {
	TrashPath    string
	OriginalPath string
	ID           int64
	IsFolder     bool
	TrashedMS    int64
	displayMeta
}

// WorkspaceMetaPath returns <root>/.incipit/workspace.toml.
func WorkspaceMetaPath(root string) string {
	return filepath.Join(root, workspaceMetaDir, workspaceMetaFile)
}

// LoadWorkspaceMeta reads <root>/.incipit/workspace.toml. When the file does
// not exist, an empty WorkspaceMeta with Version == 1 is returned.
func LoadWorkspaceMeta(root string) (*WorkspaceMeta, error) {
	data, err := os.ReadFile(WorkspaceMetaPath(root))
	if errors.Is(err, os.ErrNotExist) {
		return &WorkspaceMeta{Version: workspaceMetaVer}, nil
	}
	if err != nil {
		return nil, err
	}
	return UnmarshalWorkspaceMeta(data)
}

// SaveWorkspaceMeta writes <root>/.incipit/workspace.toml atomically and
// records the write in echo when non-nil.
func SaveWorkspaceMeta(root string, meta *WorkspaceMeta, echo *EchoTable) error {
	if meta == nil {
		meta = &WorkspaceMeta{Version: workspaceMetaVer}
	}
	out := MarshalWorkspaceMeta(meta)
	_, _, _, err := writeEchoFile(WorkspaceMetaPath(root), out, sha256.Sum256(out), echo)
	return err
}

// MarshalWorkspaceMeta emits meta as deterministic, human-readable TOML.
func MarshalWorkspaceMeta(meta *WorkspaceMeta) []byte {
	ver := meta.Version
	if ver == 0 {
		ver = workspaceMetaVer
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "version = %d\n", ver)

	smarts := slices.Clone(meta.SmartFolders)
	slices.SortFunc(smarts, func(a, b SmartFolderMeta) int {
		if c := cmp.Compare(a.Position, b.Position); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	for _, s := range smarts {
		b.WriteString("\n[[smart_folders]]\n")
		writeTOMLInt(&b, "id", s.ID)
		if s.Parent != 0 {
			writeTOMLInt(&b, "parent", s.Parent)
		}
		writeTOMLString(&b, "name", s.Name)
		writeTOMLString(&b, "query", s.Query)
		writeDisplayTOML(&b, s.displayMeta)
	}

	folders := slices.Clone(meta.Folders)
	slices.SortFunc(folders, func(a, b FolderMeta) int { return cmp.Compare(a.Path, b.Path) })
	for _, f := range folders {
		b.WriteString("\n[[folders]]\n")
		writeTOMLString(&b, "path", filepath.ToSlash(f.Path))
		if f.ID != 0 {
			writeTOMLInt(&b, "id", f.ID)
		}
		writeDisplayTOML(&b, f.displayMeta)
	}

	sheets := slices.Clone(meta.Sheets)
	slices.SortFunc(sheets, func(a, b SheetMeta) int { return cmp.Compare(a.Path, b.Path) })
	for _, s := range sheets {
		b.WriteString("\n[[sheets]]\n")
		writeTOMLString(&b, "path", filepath.ToSlash(s.Path))
		if s.ID != 0 {
			writeTOMLInt(&b, "id", s.ID)
		}
		if s.Position != 0 {
			writeTOMLInt(&b, "position", int64(s.Position))
		}
		if s.Pinned {
			writeTOMLBool(&b, "pinned", true)
		}
	}

	trash := slices.Clone(meta.Trash)
	slices.SortFunc(trash, func(a, b TrashMeta) int { return cmp.Compare(a.TrashPath, b.TrashPath) })
	for _, tr := range trash {
		b.WriteString("\n[[trash]]\n")
		writeTOMLString(&b, "trash_path", filepath.ToSlash(tr.TrashPath))
		if tr.OriginalPath != "" {
			writeTOMLString(&b, "original_path", filepath.ToSlash(tr.OriginalPath))
		}
		if tr.ID != 0 {
			writeTOMLInt(&b, "id", tr.ID)
		}
		if tr.IsFolder {
			writeTOMLBool(&b, "is_folder", true)
		}
		if tr.TrashedMS != 0 {
			writeTOMLInt(&b, "trashed_ms", tr.TrashedMS)
		}
		writeDisplayTOML(&b, tr.displayMeta)
	}

	return b.Bytes()
}

func writeDisplayTOML(b *bytes.Buffer, d displayMeta) {
	if d.Icon != "" {
		writeTOMLString(b, "icon", d.Icon)
	}
	if d.Color != 0 {
		writeTOMLInt(b, "color", int64(d.Color))
	}
	if d.Position != 0 {
		writeTOMLInt(b, "position", int64(d.Position))
	}
	if d.Pinned {
		writeTOMLBool(b, "pinned", true)
	}
	if d.Listed {
		writeTOMLBool(b, "listed", true)
	}
}

// UnmarshalWorkspaceMeta parses a workspace.toml document.
func UnmarshalWorkspaceMeta(data []byte) (*WorkspaceMeta, error) {
	meta := &WorkspaceMeta{Version: workspaceMetaVer}
	section := ""
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	for lineNo, raw := range lines {
		line := strings.TrimSpace(stripTOMLComment(raw))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[[") && strings.HasSuffix(line, "]]") {
			section = strings.TrimSpace(line[2 : len(line)-2])
			switch section {
			case "smart_folders":
				meta.SmartFolders = append(meta.SmartFolders, SmartFolderMeta{})
			case "folders":
				meta.Folders = append(meta.Folders, FolderMeta{})
			case "sheets":
				meta.Sheets = append(meta.Sheets, SheetMeta{})
			case "trash":
				meta.Trash = append(meta.Trash, TrashMeta{})
			}
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			return nil, fmt.Errorf("workspace.toml:%d: expected key = value", lineNo+1)
		}
		key := strings.TrimSpace(line[:eq])
		val := strings.TrimSpace(line[eq+1:])
		if !isValidTOMLKey(key) {
			return nil, fmt.Errorf("workspace.toml:%d: invalid key %q", lineNo+1, key)
		}
		if err := assignWorkspaceField(meta, section, key, val); err != nil {
			return nil, fmt.Errorf("workspace.toml:%d: %w", lineNo+1, err)
		}
	}
	if meta.Version > workspaceMetaVer {
		return nil, fmt.Errorf("%w: workspace.toml version %d is newer than %d", ErrNewer, meta.Version, workspaceMetaVer)
	}
	return meta, nil
}

func assignDisplayField(d *displayMeta, key, val string) error {
	switch key {
	case "icon":
		return assignTOMLString(&d.Icon, val)
	case "color":
		return assignTOMLUint8(&d.Color, val)
	case "position":
		return assignTOMLInt(&d.Position, val)
	case "pinned":
		return assignTOMLBool(&d.Pinned, val)
	case "listed":
		return assignTOMLBool(&d.Listed, val)
	}
	return nil
}

func assignWorkspaceField(meta *WorkspaceMeta, section, key, val string) error {
	switch section {
	case "", "workspace":
		if key == "version" {
			return assignTOMLInt(&meta.Version, val)
		}
	case "smart_folders":
		if len(meta.SmartFolders) == 0 {
			return fmt.Errorf("key %q outside [[smart_folders]] entry", key)
		}
		s := &meta.SmartFolders[len(meta.SmartFolders)-1]
		switch key {
		case "id":
			return assignTOMLInt64(&s.ID, val)
		case "parent":
			return assignTOMLInt64(&s.Parent, val)
		case "name":
			return assignTOMLString(&s.Name, val)
		case "query":
			return assignTOMLString(&s.Query, val)
		default:
			return assignDisplayField(&s.displayMeta, key, val)
		}
	case "folders":
		if len(meta.Folders) == 0 {
			return fmt.Errorf("key %q outside [[folders]] entry", key)
		}
		f := &meta.Folders[len(meta.Folders)-1]
		switch key {
		case "path":
			return assignTOMLPath(&f.Path, val)
		case "id":
			return assignTOMLInt64(&f.ID, val)
		default:
			return assignDisplayField(&f.displayMeta, key, val)
		}
	case "sheets":
		if len(meta.Sheets) == 0 {
			return fmt.Errorf("key %q outside [[sheets]] entry", key)
		}
		s := &meta.Sheets[len(meta.Sheets)-1]
		switch key {
		case "path":
			return assignTOMLPath(&s.Path, val)
		case "id":
			return assignTOMLInt64(&s.ID, val)
		case "position":
			return assignTOMLInt(&s.Position, val)
		case "pinned":
			return assignTOMLBool(&s.Pinned, val)
		}
	case "trash":
		if len(meta.Trash) == 0 {
			return fmt.Errorf("key %q outside [[trash]] entry", key)
		}
		tr := &meta.Trash[len(meta.Trash)-1]
		switch key {
		case "trash_path":
			return assignTOMLPath(&tr.TrashPath, val)
		case "original_path":
			return assignTOMLPath(&tr.OriginalPath, val)
		case "id":
			return assignTOMLInt64(&tr.ID, val)
		case "is_folder":
			return assignTOMLBool(&tr.IsFolder, val)
		case "trashed_ms":
			return assignTOMLInt64(&tr.TrashedMS, val)
		default:
			return assignDisplayField(&tr.displayMeta, key, val)
		}
	}
	return nil
}

func assignTOMLString(dst *string, val string) error {
	v, err := parseTOMLString(val)
	if err == nil {
		*dst = v
	}
	return err
}

func assignTOMLPath(dst *string, val string) error {
	v, err := parseTOMLString(val)
	if err == nil {
		*dst = filepath.ToSlash(v)
	}
	return err
}

func assignTOMLInt64(dst *int64, val string) error {
	n, err := parseTOMLInt(val)
	if err == nil {
		*dst = n
	}
	return err
}

func assignTOMLInt(dst *int, val string) error {
	n, err := parseTOMLInt(val)
	if err == nil {
		*dst = int(n)
	}
	return err
}

func assignTOMLUint8(dst *uint8, val string) error {
	n, err := parseTOMLInt(val)
	if err == nil {
		*dst = uint8(n)
	}
	return err
}

func assignTOMLBool(dst *bool, val string) error {
	b, err := parseTOMLBool(val)
	if err == nil {
		*dst = b
	}
	return err
}

func writeTOMLString(b *bytes.Buffer, key, val string) {
	b.WriteString(key)
	b.WriteString(" = ")
	b.WriteString(strconv.Quote(val))
	b.WriteByte('\n')
}

func writeTOMLInt(b *bytes.Buffer, key string, val int64) {
	b.WriteString(key)
	b.WriteString(" = ")
	b.WriteString(strconv.FormatInt(val, 10))
	b.WriteByte('\n')
}

func writeTOMLBool(b *bytes.Buffer, key string, val bool) {
	b.WriteString(key)
	b.WriteString(" = ")
	if val {
		b.WriteString("true\n")
	} else {
		b.WriteString("false\n")
	}
}

func stripTOMLComment(line string) string {
	inQuotes, escaped := false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' && inQuotes {
			escaped = true
			continue
		}
		if c == '"' {
			inQuotes = !inQuotes
			continue
		}
		if c == '#' && !inQuotes {
			return line[:i]
		}
	}
	return line
}

func parseTOMLString(val string) (string, error) {
	if len(val) >= 2 && val[0] == '\'' && val[len(val)-1] == '\'' {
		return val[1 : len(val)-1], nil
	}
	return strconv.Unquote(val)
}

func parseTOMLInt(val string) (int64, error) {
	return strconv.ParseInt(strings.ReplaceAll(val, "_", ""), 10, 64)
}

func parseTOMLBool(val string) (bool, error) {
	switch val {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, fmt.Errorf("invalid bool %q", val)
	}
}

func isValidTOMLKey(k string) bool {
	if k == "" {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}
