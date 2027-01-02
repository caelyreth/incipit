package storage

import (
	"cmp"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/caelyreth/incipit/internal/app/library"
	"github.com/caelyreth/incipit/internal/editor/syntax"
)

// buildLibraryRecords reconstructs library.Records from real disk folders +
// .incipit/workspace.toml + discovered sheet files.
func buildLibraryRecords(synced syncResult) library.Records {
	meta := synced.meta
	folderMetaByPath := map[string]FolderMeta{}
	usedGroupIDs := map[library.GroupID]bool{library.Inbox: true}
	var maxGroupID library.GroupID = library.Inbox
	for _, fm := range meta.Folders {
		p := filepath.ToSlash(fm.Path)
		folderMetaByPath[p] = fm
		if fm.ID > 0 {
			usedGroupIDs[library.GroupID(fm.ID)] = true
			maxGroupID = max(maxGroupID, library.GroupID(fm.ID))
		}
	}
	for _, sf := range meta.SmartFolders {
		if sf.ID > 0 {
			usedGroupIDs[library.GroupID(sf.ID)] = true
			maxGroupID = max(maxGroupID, library.GroupID(sf.ID))
		}
	}
	trashByPath := map[string]TrashMeta{}
	for _, tr := range meta.Trash {
		p := filepath.ToSlash(tr.TrashPath)
		trashByPath[p] = tr
		if tr.IsFolder && tr.ID > 0 {
			usedGroupIDs[library.GroupID(tr.ID)] = true
			maxGroupID = max(maxGroupID, library.GroupID(tr.ID))
		}
	}
	allocGroupID := func() library.GroupID {
		maxGroupID++
		for usedGroupIDs[maxGroupID] {
			maxGroupID++
		}
		usedGroupIDs[maxGroupID] = true
		return maxGroupID
	}

	var records library.Records
	hasRootSheet := false
	for _, p := range synced.pages {
		if !strings.HasPrefix(p.Path, trashDir+"/") && pathDirSlash(p.Path) == "" {
			hasRootSheet = true
			break
		}
	}
	if fm, ok := folderMetaByPath[""]; ok || hasRootSheet {
		inboxRec := library.GroupRecord{
			Group: library.Group{ID: library.Inbox, Name: library.InboxName},
		}
		if ok {
			inboxRec.Icon = fm.Icon
			inboxRec.Color = fm.Color
			inboxRec.Position = fm.Position
			inboxRec.Pinned = fm.Pinned
			inboxRec.Listed = fm.Listed
		}
		records.Groups = append(records.Groups, inboxRec)
	}

	// Sort live folders shallowest-first so parents get IDs before children.
	groupIDByPath := map[string]library.GroupID{"": library.Inbox}
	for _, rel := range sortPathsByDepth(synced.scan.folders) {
		fm, hasFM := folderMetaByPath[rel]
		id := library.GroupID(fm.ID)
		if !hasFM || id <= library.Inbox {
			id = allocGroupID()
		}
		parentRel := pathDirSlash(rel)
		var parentID library.GroupID
		if parentRel != "" {
			parentID = groupIDByPath[parentRel]
		}
		groupIDByPath[rel] = id
		records.Groups = append(records.Groups, library.GroupRecord{
			Group: library.Group{
				ID:     id,
				Parent: parentID,
				Name:   path.Base(rel),
				Icon:   fm.Icon,
				Color:  fm.Color,
				Pinned: fm.Pinned,
				Listed: fm.Listed,
			},
			Position: fm.Position,
		})
	}

	// Trashed folders under .trash/.
	for _, rel := range sortPathsByDepth(synced.scan.trashFolders) {
		tr, hasTR := trashByPath[rel]
		id := library.GroupID(tr.ID)
		if !hasTR || id <= library.Inbox {
			id = allocGroupID()
		}
		parentRel := pathDirSlash(rel)
		var parentID library.GroupID
		if parentRel != trashDir && parentRel != "" {
			parentID = groupIDByPath[parentRel]
		}
		groupIDByPath[rel] = id
		trashedAt := time.UnixMilli(tr.TrashedMS)
		if tr.TrashedMS == 0 {
			trashedAt = time.Now()
		}
		records.Groups = append(records.Groups, library.GroupRecord{
			Group: library.Group{
				ID:      id,
				Parent:  parentID,
				Name:    path.Base(rel),
				Icon:    tr.Icon,
				Color:   tr.Color,
				Trashed: trashedAt,
				Pinned:  tr.Pinned,
				Listed:  tr.Listed,
			},
			Position: tr.Position,
		})
	}

	// Smart folders from workspace.toml.
	for _, sf := range meta.SmartFolders {
		id := library.GroupID(sf.ID)
		if id <= library.Inbox {
			id = allocGroupID()
		}
		records.Groups = append(records.Groups, library.GroupRecord{
			Group: library.Group{
				ID:     id,
				Parent: library.GroupID(sf.Parent),
				Name:   sf.Name,
				Query:  sf.Query,
				Icon:   sf.Icon,
				Color:  sf.Color,
				Pinned: sf.Pinned,
				Listed: sf.Listed,
			},
			Position: sf.Position,
		})
	}

	// Sheet records from discovered plain files + workspace.toml sheet/trash metadata.
	sheetMetaByPath := map[string]SheetMeta{}
	for _, sm := range meta.Sheets {
		sheetMetaByPath[filepath.ToSlash(sm.Path)] = sm
	}
	for _, p := range synced.pages {
		rel := p.Path
		inTrash := strings.HasPrefix(rel, trashDir+"/")
		var sh library.SheetRecord
		sh.ID = library.SheetID(p.Key)
		sh.Created = p.Created
		sh.Updated = p.Updated
		if inTrash {
			tr := trashByPath[rel]
			dir := pathDirSlash(rel)
			if gid, ok := groupIDByPath[dir]; ok {
				sh.Group = gid
			} else if origDir := pathDirSlash(tr.OriginalPath); origDir != "" {
				if gid, ok := groupIDByPath[origDir]; ok {
					sh.Group = gid
				} else {
					sh.Group = library.Inbox
				}
			} else {
				sh.Group = library.Inbox
			}
			if tr.TrashedMS > 0 {
				sh.Trashed = time.UnixMilli(tr.TrashedMS)
			} else {
				sh.Trashed = p.Updated
			}
			sh.Position = tr.Position
			sh.Pinned = tr.Pinned
		} else {
			dir := pathDirSlash(rel)
			if gid, ok := groupIDByPath[dir]; ok {
				sh.Group = gid
			} else {
				sh.Group = library.Inbox
			}
			if sm, ok := sheetMetaByPath[rel]; ok {
				sh.Position = sm.Position
				sh.Pinned = sm.Pinned
			}
		}
		records.Sheets = append(records.Sheets, sh)
	}
	return records
}

// resolveGroupDirs computes the slash-relative directory path for every real
// (non-smart) folder in records, mapping library.Inbox to "".
func resolveGroupDirs(records library.Records) map[library.GroupID]string {
	byID := make(map[library.GroupID]library.GroupRecord, len(records.Groups))
	for _, g := range records.Groups {
		byID[g.ID] = g
	}
	groupDir := map[library.GroupID]string{library.Inbox: ""}
	var resolve func(id library.GroupID, depth int) string
	resolve = func(id library.GroupID, depth int) string {
		if d, ok := groupDir[id]; ok {
			return d
		}
		if depth > 32 {
			return ""
		}
		g, ok := byID[id]
		if !ok || g.Smart() || g.ID == library.Inbox {
			return ""
		}
		seg := sanitizeFileSegment(g.Name, fmt.Sprintf("folder-%d", g.ID))
		var parent string
		if g.Parent != 0 && g.Parent != library.Inbox {
			parent = resolve(g.Parent, depth+1)
		}
		var dir string
		if !g.Trashed.IsZero() {
			if strings.HasPrefix(parent, trashDir+"/") || parent == trashDir {
				dir = path.Join(parent, seg)
			} else if parent != "" {
				dir = path.Join(trashDir, parent, seg)
			} else {
				dir = path.Join(trashDir, seg)
			}
		} else if parent != "" {
			dir = path.Join(parent, seg)
		} else {
			dir = seg
		}
		groupDir[id] = dir
		return dir
	}
	for _, g := range records.Groups {
		if !g.Smart() && g.ID != library.Inbox {
			resolve(g.ID, 0)
		}
	}
	return groupDir
}

func (s *Store) reconcileLibraryFolders(
	records library.Records,
	prevMeta *WorkspaceMeta,
	cachedByKey map[PageKey]cachedFileRow,
	usedPaths map[string]bool,
	movedPaths map[PageKey]string,
) (map[library.GroupID]string, error) {
	byID := make(map[library.GroupID]library.GroupRecord, len(records.Groups))
	for _, g := range records.Groups {
		byID[g.ID] = g
	}
	prevDirByID := map[library.GroupID]string{}
	for _, fm := range prevMeta.Folders {
		if fm.ID > 0 {
			prevDirByID[library.GroupID(fm.ID)] = filepath.ToSlash(fm.Path)
		}
	}
	for _, tr := range prevMeta.Trash {
		if tr.IsFolder && tr.ID > 0 {
			prevDirByID[library.GroupID(tr.ID)] = filepath.ToSlash(tr.TrashPath)
		}
	}

	groupDir := resolveGroupDirs(records)

	// Order real folders shallowest first.
	var realGroups []library.GroupRecord
	for _, g := range records.Groups {
		if g.Smart() || g.ID == library.Inbox {
			continue
		}
		realGroups = append(realGroups, g)
	}
	slices.SortFunc(realGroups, func(a, b library.GroupRecord) int {
		da, db := strings.Count(groupDir[a.ID], "/"), strings.Count(groupDir[b.ID], "/")
		if da != db {
			return cmp.Compare(da, db)
		}
		return cmp.Compare(a.ID, b.ID)
	})

	for _, g := range realGroups {
		newDir := groupDir[g.ID]
		oldDir := prevDirByID[g.ID]
		newFull := filepath.Join(s.root, filepath.FromSlash(newDir))
		if oldDir != "" && oldDir != newDir {
			oldFull := filepath.Join(s.root, filepath.FromSlash(oldDir))
			if info, err := os.Stat(oldFull); err == nil && info.IsDir() {
				if err := os.MkdirAll(filepath.Dir(newFull), 0o755); err != nil {
					return nil, err
				}
				if err := os.Rename(oldFull, newFull); err == nil {
					prefix := oldDir + "/"
					for key, r := range cachedByKey {
						if strings.HasPrefix(r.relPath, prefix) {
							delete(usedPaths, strings.ToLower(r.relPath))
							r.relPath = newDir + "/" + strings.TrimPrefix(r.relPath, prefix)
							usedPaths[strings.ToLower(r.relPath)] = true
							cachedByKey[key] = r
							movedPaths[key] = r.relPath
						}
					}
				}
			}
		}
		if err := os.MkdirAll(newFull, 0o755); err != nil {
			return nil, err
		}
	}

	// Remove empty directories left behind by hard-deleted folders.
	activeDirs := map[string]bool{}
	for _, d := range groupDir {
		if d != "" {
			activeDirs[d] = true
		}
	}
	for id, oldDir := range prevDirByID {
		if oldDir == "" || activeDirs[oldDir] {
			continue
		}
		if _, exists := byID[id]; !exists {
			_ = os.Remove(filepath.Join(s.root, filepath.FromSlash(oldDir)))
		}
	}
	return groupDir, nil
}

func targetDirForSheet(sh library.SheetRecord, groupDir map[library.GroupID]string) string {
	gDir := groupDir[sh.Group]
	if sh.Trashed.IsZero() {
		return gDir
	}
	if strings.HasPrefix(gDir, trashDir+"/") || gDir == trashDir {
		return gDir
	}
	return trashDir
}

func groupDisplayMeta(g library.GroupRecord) displayMeta {
	return displayMeta{
		Icon:     g.Icon,
		Color:    g.Color,
		Position: g.Position,
		Pinned:   g.Pinned,
		Listed:   g.Listed,
	}
}

func buildWorkspaceMeta(records library.Records, groupDir map[library.GroupID]string, cachedByKey map[PageKey]cachedFileRow) *WorkspaceMeta {
	meta := &WorkspaceMeta{Version: workspaceMetaVer}
	if groupDir == nil {
		groupDir = resolveGroupDirs(records)
	}

	for _, g := range records.Groups {
		if g.Smart() {
			meta.SmartFolders = append(meta.SmartFolders, SmartFolderMeta{
				ID:          int64(g.ID),
				Parent:      int64(g.Parent),
				Name:        g.Name,
				Query:       g.Query,
				displayMeta: groupDisplayMeta(g),
			})
			continue
		}
		dir := groupDir[g.ID]
		if !g.Trashed.IsZero() {
			meta.Trash = append(meta.Trash, TrashMeta{
				TrashPath:   dir,
				ID:          int64(g.ID),
				IsFolder:    true,
				TrashedMS:   g.Trashed.UnixMilli(),
				displayMeta: groupDisplayMeta(g),
			})
			continue
		}
		meta.Folders = append(meta.Folders, FolderMeta{
			Path:        dir,
			ID:          int64(g.ID),
			displayMeta: groupDisplayMeta(g),
		})
	}

	recorded := map[PageKey]bool{}
	for _, sh := range records.Sheets {
		key := PageKey(sh.ID)
		row, ok := cachedByKey[key]
		if !ok || row.relPath == "" {
			continue
		}
		recorded[key] = true
		if !sh.Trashed.IsZero() {
			origDir := groupDir[sh.Group]
			origPath := path.Base(row.relPath)
			if origDir != "" && !strings.HasPrefix(origDir, trashDir) {
				origPath = path.Join(origDir, origPath)
			}
			meta.Trash = append(meta.Trash, TrashMeta{
				TrashPath:    row.relPath,
				OriginalPath: origPath,
				ID:           int64(sh.ID),
				IsFolder:     false,
				TrashedMS:    sh.Trashed.UnixMilli(),
				displayMeta:  displayMeta{Position: sh.Position, Pinned: sh.Pinned},
			})
			continue
		}
		meta.Sheets = append(meta.Sheets, SheetMeta{
			Path:     row.relPath,
			ID:       int64(sh.ID),
			Position: sh.Position,
			Pinned:   sh.Pinned,
		})
	}
	// Preserve any written pages not yet listed in records.Sheets.
	for key, row := range cachedByKey {
		if recorded[key] || row.relPath == "" {
			continue
		}
		meta.Sheets = append(meta.Sheets, SheetMeta{
			Path: row.relPath,
			ID:   int64(key),
		})
	}
	return meta
}

func updateWorkspaceMetaSheets(meta *WorkspaceMeta, cachedByKey map[PageKey]cachedFileRow, deleted map[PageKey]bool) {
	kept := meta.Sheets[:0]
	seen := map[PageKey]bool{}
	for _, sm := range meta.Sheets {
		k := PageKey(sm.ID)
		if deleted[k] {
			continue
		}
		if row, ok := cachedByKey[k]; ok {
			sm.Path = row.relPath
			seen[k] = true
			kept = append(kept, sm)
		}
	}
	for key, row := range cachedByKey {
		if seen[key] || deleted[key] || row.relPath == "" || strings.HasPrefix(row.relPath, trashDir+"/") {
			continue
		}
		kept = append(kept, SheetMeta{Path: row.relPath, ID: int64(key)})
	}
	meta.Sheets = kept

	keptTrash := meta.Trash[:0]
	for _, tr := range meta.Trash {
		if !tr.IsFolder && deleted[PageKey(tr.ID)] {
			continue
		}
		keptTrash = append(keptTrash, tr)
	}
	meta.Trash = keptTrash
}

func sortPathsByDepth(paths []string) []string {
	out := slices.Clone(paths)
	slices.SortFunc(out, func(a, b string) int {
		if c := cmp.Compare(strings.Count(a, "/"), strings.Count(b, "/")); c != 0 {
			return c
		}
		return cmp.Compare(a, b)
	})
	return out
}

func pathDirSlash(rel string) string {
	dir := path.Dir(filepath.ToSlash(rel))
	if dir == "." || dir == "/" {
		return ""
	}
	return dir
}

func sanitizeFileSegment(raw, fallback string) string {
	var b strings.Builder
	count := 0
	for _, r := range strings.TrimSpace(raw) {
		if count >= 60 {
			break
		}
		switch {
		case r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|':
			b.WriteByte('-')
		case unicode.IsControl(r):
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
		count++
	}
	s := strings.Trim(strings.TrimSpace(b.String()), ".")
	if s == "" || s == "." || s == ".." || isReservedTopEntry(s) || strings.HasPrefix(s, ".") {
		return fallback
	}
	return s
}

func allocSheetRelPath(dir, title string, key PageKey, format syntax.FormatID, used map[string]bool) string {
	stem := sanitizeFileSegment(title, fmt.Sprintf("sheet-%d", key))
	ext := FileExt(format)
	return allocUniquePath(dir, stem+ext, used)
}

func allocUniquePath(dir, base string, used map[string]bool) string {
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for n := 0; ; n++ {
		name := base
		if n > 0 {
			name = fmt.Sprintf("%s %d%s", stem, n+1, ext)
		}
		candidate := name
		if dir != "" {
			candidate = path.Join(dir, name)
		}
		if !used[strings.ToLower(candidate)] {
			return candidate
		}
	}
}
