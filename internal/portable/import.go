package portable

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/woyin/skills-manager/internal/registry"
	"os"
	"path/filepath"
	"reflect"
)

// Write never overwrites a bundle or exposes a partial file under its final name.
func (b *Bundle) Write(path string) error { return b.Export(path, true) }

// Export checks the encoded size and destination even in preview mode.
func (b *Bundle) Export(path string, apply bool) error {
	if err := b.validate(); err != nil {
		return err
	}
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	if len(data) > maxBundle {
		return fmt.Errorf("encoded bundle exceeds %d bytes", maxBundle)
	}
	if _, err := os.Lstat(path); err == nil {
		return &os.PathError{Op: "export", Path: path, Err: os.ErrExist}
	} else if !os.IsNotExist(err) {
		return err
	}
	info, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("invalid export directory: %s", filepath.Dir(path))
	}
	if !apply {
		return nil
	}
	return publish(path, data)
}
func publish(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".sm-sync-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Link(f.Name(), path)
}

type Change struct {
	Path   string `json:"path"`
	Action string `json:"action"`
}
type addition struct {
	Change
	skill   *Skill
	profile []byte
}

// Plan the whole import first. Existing entries are either identical or a conflict.
func (b *Bundle) Import(regDir, profiles string, apply bool) ([]Change, error) {
	if err := b.validate(); err != nil {
		return nil, err
	}
	var plan []addition
	for _, s := range b.Skills {
		dir := filepath.Join(regDir, "skills", s.Category)
		dest := filepath.Join(dir, s.Name)
		for _, p := range []string{regDir, filepath.Join(regDir, "skills"), dir} {
			if err := checkDirectory(p); err != nil {
				return nil, err
			}
		}
		matches, err := registry.New(regDir).FindSkillCategories(s.Name)
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		for _, m := range matches {
			if m.Category != s.Category {
				return nil, fmt.Errorf("skill %s already exists under %s", s.Name, m.Category)
			}
		}
		a := addition{Change: Change{dest, "add"}, skill: &s}
		if _, err := os.Lstat(dest); err == nil {
			existing, e := Collect(regDir, profiles, []string{s.Name}, nil)
			if e != nil {
				return nil, e
			}
			if !reflect.DeepEqual(existing.Skills[0], s) {
				return nil, fmt.Errorf("different skill already exists: %s", dest)
			}
			a.Action = "keep"
		} else if !os.IsNotExist(err) {
			return nil, err
		}
		plan = append(plan, a)
	}
	for _, p := range b.Profiles {
		if err := checkDirectory(profiles); err != nil {
			return nil, err
		}
		dest := filepath.Join(profiles, p.Name+".json")
		data, err := json.MarshalIndent(p.Profile, "", "  ")
		if err != nil {
			return nil, err
		}
		a := addition{Change: Change{dest, "add"}, profile: data}
		if info, err := os.Lstat(dest); err == nil {
			if !info.Mode().IsRegular() || info.Size() > maxBundle {
				return nil, fmt.Errorf("invalid profile: %s", dest)
			}
			old, err := os.ReadFile(dest)
			if err != nil {
				return nil, err
			}
			var prior NamedProfile
			if decode(old, &prior.Profile) != nil || !reflect.DeepEqual(prior.Profile, p.Profile) {
				return nil, fmt.Errorf("different profile already exists: %s", dest)
			}
			a.Action = "keep"
		} else if !os.IsNotExist(err) {
			return nil, err
		}
		plan = append(plan, a)
	}
	var changes []Change
	var created []string
	for _, a := range plan {
		changes = append(changes, a.Change)
		if !apply || a.Action == "keep" {
			continue
		}
		if err := a.create(); err != nil {
			for i := len(created) - 1; i >= 0; i-- {
				err = errors.Join(err, os.RemoveAll(created[i]))
			}
			return changes, err
		}
		created = append(created, a.Path)
	}
	return changes, nil
}
func checkDirectory(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("expected directory: %s", path)
	}
	return nil
}
func (a addition) create() (err error) {
	if err = os.MkdirAll(filepath.Dir(a.Path), 0700); err != nil {
		return err
	}
	if a.skill == nil {
		return publish(a.Path, a.profile)
	}
	if err = os.Mkdir(a.Path, 0700); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(a.Path))
		}
	}()
	root, err := os.OpenRoot(a.Path)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, e := range a.skill.Files {
		if e.Dir {
			if err = root.Mkdir(e.Path, 0700); err != nil {
				return err
			}
			continue
		}
		mode := os.FileMode(0600)
		if e.Executable {
			mode = 0700
		}
		f, err := root.OpenFile(e.Path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return err
		}
		_, err = f.Write(e.Data)
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	return nil
}
