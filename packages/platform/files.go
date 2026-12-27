package platform

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"minisend/packages/core"
	"os"
	"path/filepath"
	"strings"
)

func Sources(paths []string) ([]core.Source, error) {
	var result []core.Source
	for _, p := range paths {
		base, err := filepath.Abs(p)
		if err != nil {
			return nil, err
		}
		err = filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("not a regular file: %s", path)
			}
			rel, err := filepath.Rel(filepath.Dir(base), path)
			if err != nil {
				return err
			}
			typ, _, _ := mime.ParseMediaType(mime.TypeByExtension(filepath.Ext(rel)))
			if typ == "" {
				typ = "application/octet-stream"
			}
			result = append(result, core.Source{File: core.File{Name: filepath.ToSlash(rel), Size: info.Size(), Type: typ}, Open: func() (io.ReadCloser, error) { return os.Open(path) }})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if len(result) == 0 {
		return nil, errors.New("no regular files to send")
	}
	return result, nil
}

// ValidateOnly defers destination policy until the desktop user chooses a folder.
type ValidateOnly struct{}

func (ValidateOnly) Skip(name string) (bool, error)      { _, err := local(name); return false, err }
func (ValidateOnly) Create(string) (core.Pending, error) { return nil, fs.ErrPermission }

type Folder struct {
	*os.Root
	policy string
}

func OpenFolder(path, policy string) (*Folder, error) {
	switch policy {
	case "rename", "skip", "overwrite":
	default:
		return nil, errors.New("invalid conflict policy")
	}
	if err := os.MkdirAll(path, 0755); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	return &Folder{root, policy}, nil
}
func local(name string) (string, error) {
	if name == "." || !fs.ValidPath(name) || strings.ContainsAny(name, "\\:\x00") {
		return "", fs.ErrInvalid
	}
	return filepath.Localize(name)
}
func (f *Folder) Skip(name string) (bool, error) {
	n, err := local(name)
	if err != nil {
		return false, err
	}
	st, err := f.Lstat(n)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !st.Mode().IsRegular() {
		return false, fmt.Errorf("destination not a regular file: %s", n)
	}
	return f.policy == "skip", nil
}

type partial struct {
	*os.File
	parent             *os.Root
	temp, name, policy string
}

func (f *Folder) Create(name string) (core.Pending, error) {
	n, err := local(name)
	if err != nil {
		return nil, err
	}
	dir, base := filepath.Split(n)
	if dir == "" {
		dir = "."
	}
	if err = f.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	parent, err := f.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	tmp := ".minisend-" + rand.Text() + ".part"
	file, err := parent.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		parent.Close()
		return nil, err
	}
	return &partial{file, parent, tmp, base, f.policy}, nil
}

// Abort also releases the directory handle after Commit.
func (p *partial) Abort() {
	p.Close()
	if p.temp != "" {
		p.parent.Remove(p.temp)
	}
	p.parent.Close()
}
func (p *partial) Commit() error {
	if err := p.Close(); err != nil {
		return err
	}
	if p.policy == "overwrite" {
		if err := p.parent.Rename(p.temp, p.name); err != nil {
			return err
		}
		p.temp = ""
		return nil
	}
	ext := filepath.Ext(p.name)
	if ext == p.name {
		ext = ""
	}
	target := p.name
	// Publish a complete file without replacing a concurrent writer.
	for i := 1; ; i++ {
		err := publishFile(p.parent, p.temp, target)
		if !os.IsExist(err) {
			return err
		}
		if p.policy == "skip" {
			return nil
		}
		target = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(p.name, ext), i, ext)
	}
}
