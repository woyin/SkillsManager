package portable

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBundleIdentity(t *testing.T) {
	b := Bundle{Version: 1, Skills: []Skill{{Name: "demo", Category: "global", Files: []Entry{{Path: "SKILL.md", Data: []byte("---\nname: other\ndescription: example\n---\n")}}}}}
	if _, err := b.Import(t.TempDir(), t.TempDir(), true); err == nil {
		t.Fatal("accepted mismatched skill name")
	}
}

func TestOfflineRoundTrip(t *testing.T) {
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	reg, profiles := t.TempDir(), t.TempDir()
	src := filepath.Join(reg, "skills/global/demo")
	must(os.MkdirAll(src, 0755))
	must(os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("demo"), 0644))
	must(os.WriteFile(filepath.Join(profiles, "team.json"), []byte(`{"skills":["demo"]}`), 0600))
	b, e := Collect(reg, profiles, nil, []string{"team"})
	must(e)
	file := filepath.Join(t.TempDir(), "env.json")
	must(b.Export(file, false))
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("preview published file")
	}
	must(b.Write(file))
	if err := b.Export(file, false); !os.IsExist(err) {
		t.Fatal("preview missed existing destination", err)
	}
	b, e = Read(file)
	must(e)
	dst := t.TempDir()
	target := filepath.Join(dst, "registry")
	p := filepath.Join(dst, "profiles")
	_, e = b.Import(target, p, false)
	must(e)
	if _, e := os.Stat(target); !os.IsNotExist(e) {
		t.Fatal("preview wrote files")
	}
	_, e = b.Import(target, p, true)
	must(e)
	_, e = b.Import(target, p, true)
	must(e)
	out := filepath.Join(target, "skills/global/demo/SKILL.md")
	data, e := os.ReadFile(out)
	must(e)
	if string(data) != "demo" {
		t.Fatal(string(data))
	}
	must(os.WriteFile(out, []byte("edited"), 0600))
	if _, e = b.Import(target, p, true); e == nil {
		t.Fatal("accepted conflict")
	}
	b.Skills[0].Files[0].Path = "../bad"
	if _, e = b.Import(target, p, true); e == nil {
		t.Fatal("accepted path")
	}
}
