package gonfig

import (
	"fmt"

	"github.com/crazy-max/gonfig/file"
)

// FileLoader is the structure representring a file loader.
type FileLoader struct {
	filename string
	cfg      FileLoaderConfig
}

// FileLoaderConfig loads a configuration from a file.
type FileLoaderConfig struct {
	// Filename is the configuration file path to try first. A path referencing
	// an unset environment variable is skipped unless RequireExplicitFilename is set.
	Filename string

	// Finder supplies default paths to search when Filename is empty or
	// when it is missing or not a regular file and RequireExplicitFilename is false.
	Finder Finder

	// RequireExplicitFilename requires Filename to name a regular file when non-empty,
	// including when it contains only whitespace.
	// An empty Filename still uses Finder for optional discovery.
	RequireExplicitFilename bool
}

// NewFileLoader creates a new Loader fromt the FileLoaderConfig cfg.
func NewFileLoader(cfg FileLoaderConfig) *FileLoader {
	return &FileLoader{
		cfg: cfg,
	}
}

// GetFilename returns the configuration file if any.
func (l *FileLoader) GetFilename() string {
	return l.filename
}

// Load loads the configuration from a file and/or finders.
func (l *FileLoader) Load(cfg interface{}) (bool, error) {
	var err error

	if l.cfg.RequireExplicitFilename && l.cfg.Filename != "" {
		l.filename, err = findFile([]string{l.cfg.Filename}, true)
	} else {
		l.filename, err = l.cfg.Finder.Find(l.cfg.Filename)
	}
	if err != nil {
		return false, err
	}

	if len(l.filename) == 0 {
		return false, nil
	}

	if err := file.Decode(l.filename, cfg); err != nil {
		return false, fmt.Errorf("failed to decode configuration from file %s: %w", l.filename, err)
	}

	return true, nil
}
