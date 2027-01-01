package storage

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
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

// SmartFolderMeta describes a query-backed smart folder.
type SmartFolderMeta struct {
	ID       int64
	Parent   int64
	Name     string
	Query    string
	Icon     string
	Color    uint8
	Position int
	Pinned   bool
	Listed   bool
}

// FolderMeta describes presentation and ordering overrides for a real folder.
type FolderMeta struct {
	Path     string
	ID       int64
	Icon     string
	Color    uint8
	Position int
	Pinned   bool
	Listed   bool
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
	Icon         string
	Color        uint8
	Position     int
	Pinned       bool
	Listed       bool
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
	target := WorkspaceMetaPath(root)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	hash := sha256.Sum256(out)
	if echo != nil {
		echo.Record(target, hash)
	}
	err := writePreparedFile(target, func(w io.Writer) error {
		_, werr := w.Write(out)
		return werr
	}, nil)
	if err != nil {
		if echo != nil {
			echo.Remove(target, hash)
		}
		return err
	}
	if echo != nil {
		echo.Record(target, hash)
	}
	return nil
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
		if s.Icon != "" {
			writeTOMLString(&b, "icon", s.Icon)
		}
		if s.Color != 0 {
			writeTOMLInt(&b, "color", int64(s.Color))
		}
		if s.Position != 0 {
			writeTOMLInt(&b, "position", int64(s.Position))
		}
		if s.Pinned {
			writeTOMLBool(&b, "pinned", true)
		}
		if s.Listed {
			writeTOMLBool(&b, "listed", true)
		}
	}

	folders := slices.Clone(meta.Folders)
	slices.SortFunc(folders, func(a, b FolderMeta) int {
		return cmp.Compare(a.Path, b.Path)
	})
	for _, f := range folders {
		b.WriteString("\n[[folders]]\n")
		writeTOMLString(&b, "path", filepath.ToSlash(f.Path))
		if f.ID != 0 {
			writeTOMLInt(&b, "id", f.ID)
		}
		if f.Icon != "" {
			writeTOMLString(&b, "icon", f.Icon)
		}
		if f.Color != 0 {
			writeTOMLInt(&b, "color", int64(f.Color))
		}
		if f.Position != 0 {
			writeTOMLInt(&b, "position", int64(f.Position))
		}
		if f.Pinned {
			writeTOMLBool(&b, "pinned", true)
		}
		if f.Listed {
			writeTOMLBool(&b, "listed", true)
		}
	}

	sheets := slices.Clone(meta.Sheets)
	slices.SortFunc(sheets, func(a, b SheetMeta) int {
		return cmp.Compare(a.Path, b.Path)
	})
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
	slices.SortFunc(trash, func(a, b TrashMeta) int {
		return cmp.Compare(a.TrashPath, b.TrashPath)
	})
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
		if tr.Icon != "" {
			writeTOMLString(&b, "icon", tr.Icon)
		}
		if tr.Color != 0 {
			writeTOMLInt(&b, "color", int64(tr.Color))
		}
		if tr.Position != 0 {
			writeTOMLInt(&b, "position", int64(tr.Position))
		}
		if tr.Pinned {
			writeTOMLBool(&b, "pinned", true)
		}
		if tr.Listed {
			writeTOMLBool(&b, "listed", true)
		}
	}

	return b.Bytes()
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

func assignWorkspaceField(meta *WorkspaceMeta, section, key, val string) error {
	switch section {
	case "", "workspace":
		if key == "version" {
			n, err := parseTOMLInt(val)
			if err != nil {
				return err
			}
			meta.Version = int(n)
		}
	case "smart_folders":
		if len(meta.SmartFolders) == 0 {
			return fmt.Errorf("key %q outside [[smart_folders]] entry", key)
		}
		s := &meta.SmartFolders[len(meta.SmartFolders)-1]
		switch key {
		case "id":
			n, err := parseTOMLInt(val)
			if err != nil {
				return err
			}
			s.ID = n
		case "parent":
			n, err := parseTOMLInt(val)
			if err != nil {
				return err
			}
			s.Parent = n
		case "name":
			v, err := parseTOMLString(val)
			if err != nil {
				return err
			}
			s.Name = v
		case "query":
			v, err := parseTOMLString(val)
			if err != nil {
				return err
			}
			s.Query = v
		case "icon":
			v, err := parseTOMLString(val)
			if err != nil {
				return err
			}
			s.Icon = v
		case "color":
			n, err := parseTOMLInt(val)
			if err != nil {
				return err
			}
			s.Color = uint8(n)
		case "position":
			n, err := parseTOMLInt(val)
			if err != nil {
				return err
			}
			s.Position = int(n)
		case "pinned":
			b, err := parseTOMLBool(val)
			if err != nil {
				return err
			}
			s.Pinned = b
		case "listed":
			b, err := parseTOMLBool(val)
			if err != nil {
				return err
			}
			s.Listed = b
		}
	case "folders":
		if len(meta.Folders) == 0 {
			return fmt.Errorf("key %q outside [[folders]] entry", key)
		}
		f := &meta.Folders[len(meta.Folders)-1]
		switch key {
		case "path":
			v, err := parseTOMLString(val)
			if err != nil {
				return err
			}
			f.Path = filepath.ToSlash(v)
		case "id":
			n, err := parseTOMLInt(val)
			if err != nil {
				return err
			}
			f.ID = n
		case "icon":
			v, err := parseTOMLString(val)
			if err != nil {
				return err
			}
			f.Icon = v
		case "color":
			n, err := parseTOMLInt(val)
			if err != nil {
				return err
			}
			f.Color = uint8(n)
		case "position":
			n, err := parseTOMLInt(val)
			if err != nil {
				return err
			}
			f.Position = int(n)
		case "pinned":
			b, err := parseTOMLBool(val)
			if err != nil {
				return err
			}
			f.Pinned = b
		case "listed":
			b, err := parseTOMLBool(val)
			if err != nil {
				return err
			}
			f.Listed = b
		}
	case "sheets":
		if len(meta.Sheets) == 0 {
			return fmt.Errorf("key %q outside [[sheets]] entry", key)
		}
		s := &meta.Sheets[len(meta.Sheets)-1]
		switch key {
		case "path":
			v, err := parseTOMLString(val)
			if err != nil {
				return err
			}
			s.Path = filepath.ToSlash(v)
		case "id":
			n, err := parseTOMLInt(val)
			if err != nil {
				return err
			}
			s.ID = n
		case "position":
			n, err := parseTOMLInt(val)
			if err != nil {
				return err
			}
			s.Position = int(n)
		case "pinned":
			b, err := parseTOMLBool(val)
			if err != nil {
				return err
			}
			s.Pinned = b
		}
	case "trash":
		if len(meta.Trash) == 0 {
			return fmt.Errorf("key %q outside [[trash]] entry", key)
		}
		tr := &meta.Trash[len(meta.Trash)-1]
		switch key {
		case "trash_path":
			v, err := parseTOMLString(val)
			if err != nil {
				return err
			}
			tr.TrashPath = filepath.ToSlash(v)
		case "original_path":
			v, err := parseTOMLString(val)
			if err != nil {
				return err
			}
			tr.OriginalPath = filepath.ToSlash(v)
		case "id":
			n, err := parseTOMLInt(val)
			if err != nil {
				return err
			}
			tr.ID = n
		case "is_folder":
			b, err := parseTOMLBool(val)
			if err != nil {
				return err
			}
			tr.IsFolder = b
		case "trashed_ms":
			n, err := parseTOMLInt(val)
			if err != nil {
				return err
			}
			tr.TrashedMS = n
		case "icon":
			v, err := parseTOMLString(val)
			if err != nil {
				return err
			}
			tr.Icon = v
		case "color":
			n, err := parseTOMLInt(val)
			if err != nil {
				return err
			}
			tr.Color = uint8(n)
		case "position":
			n, err := parseTOMLInt(val)
			if err != nil {
				return err
			}
			tr.Position = int(n)
		case "pinned":
			b, err := parseTOMLBool(val)
			if err != nil {
				return err
			}
			tr.Pinned = b
		case "listed":
			b, err := parseTOMLBool(val)
			if err != nil {
				return err
			}
			tr.Listed = b
		}
	}
	return nil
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
	inQuotes := false
	escaped := false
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
