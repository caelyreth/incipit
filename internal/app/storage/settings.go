package storage

import (
	"errors"
	"io"
	"os"
	"path/filepath"
)

const settingsFileName = "settings.json"

// SettingsPath returns <root>/.incipit/settings.json.
func SettingsPath(root string) string {
	return filepath.Join(root, workspaceMetaDir, settingsFileName)
}

// LoadSettings returns the portable settings record from
// <root>/.incipit/settings.json, or nil for a notebook that has never saved one.
func (s *Store) LoadSettings() ([]byte, error) {
	data, err := os.ReadFile(SettingsPath(s.root))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return data, nil
}

func (s *Store) saveSettings(data []byte) error {
	target := SettingsPath(s.root)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	return writePreparedFile(target, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	}, nil)
}
