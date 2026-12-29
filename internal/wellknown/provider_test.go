package wellknown

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFetchAllV1(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/agent-skills/index.json":
			fmt.Fprint(w, `{"skills":[{"name":"demo","description":"Demo skill","files":["SKILL.md","assets/example.txt"]}]}`)
		case "/.well-known/agent-skills/demo/SKILL.md":
			fmt.Fprint(w, "---\nname: demo\ndescription: Demo skill\n---\n# Demo\n")
		case "/.well-known/agent-skills/demo/assets/example.txt":
			fmt.Fprint(w, "example")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	skills, err := FetchAll(context.Background(), server.URL)
	if err != nil {
		t.Fatalf("FetchAll: %v", err)
	}
	if len(skills) != 1 {
		t.Fatalf("got %d skills, want 1", len(skills))
	}
	got := skills[0]
	if got.Name != "demo" || got.InstallName != "demo" || string(got.Files["assets/example.txt"]) != "example" {
		t.Fatalf("unexpected v1 skill: %+v", got)
	}
}

func TestFetchAllV2SkillMDVerifiesDigest(t *testing.T) {
	content := []byte("---\nname: demo\ndescription: Demo skill\n---\n# Demo\n")
	digest := sha256.Sum256(content)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/agent-skills/index.json":
			fmt.Fprintf(w, `{"$schema":%q,"skills":[{"name":"demo","description":"Demo skill","type":"skill-md","url":"/artifacts/demo.md","digest":"sha256:%s"}]}`,
				DiscoverySchemaV2, hex.EncodeToString(digest[:]))
		case "/artifacts/demo.md":
			_, _ = w.Write(content)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	skills, err := FetchAll(context.Background(), server.URL)
	if err != nil {
		t.Fatalf("FetchAll: %v", err)
	}
	if len(skills) != 1 || string(skills[0].Files["SKILL.md"]) != string(content) {
		t.Fatalf("unexpected v2 skills: %+v", skills)
	}
}

func TestFetchAllV2Archive(t *testing.T) {
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	file, err := writer.Create("SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.Write([]byte("---\nname: Archive Demo\ndescription: Archive skill\n---\n# Demo\n"))
	asset, err := writer.Create("assets/example.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = asset.Write([]byte("example"))
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	content := archive.Bytes()
	digest := sha256.Sum256(content)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/agent-skills/index.json":
			fmt.Fprintf(w, `{"$schema":%q,"skills":[{"name":"archive-demo","description":"Archive skill","type":"archive","url":"/artifacts/demo.zip","digest":"sha256:%s"}]}`,
				DiscoverySchemaV2, hex.EncodeToString(digest[:]))
		case "/artifacts/demo.zip":
			_, _ = w.Write(content)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	skills, err := FetchAll(context.Background(), server.URL)
	if err != nil {
		t.Fatalf("FetchAll: %v", err)
	}
	if len(skills) != 1 || string(skills[0].Files["assets/example.txt"]) != "example" {
		t.Fatalf("unexpected archive skills: %+v", skills)
	}
}

func TestFetchAllRejectsUnsafeV1Paths(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/agent-skills/index.json" {
			fmt.Fprint(w, `{"skills":[{"name":"demo","description":"Demo skill","files":["SKILL.md","../escape"]}]}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	skills, err := FetchAll(context.Background(), server.URL)
	if err == nil || len(skills) != 0 {
		t.Fatalf("FetchAll returned (%+v, %v), want no skills and an error", skills, err)
	}
}

func TestSelectorFromDirectSkillURL(t *testing.T) {
	if got := Selector("https://example.test/product/.well-known/agent-skills/demo"); got != "demo" {
		t.Fatalf("Selector = %q, want demo", got)
	}
	if got := Selector("https://example.test/.well-known/skills/index.json"); got != "" {
		t.Fatalf("Selector from index = %q, want empty", got)
	}
}

func TestFetchAllStopsProbingAfterFirstHit(t *testing.T) {
	var indexRequests atomic.Int32
	var fallbackRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/agent-skills/index.json":
			indexRequests.Add(1)
			fmt.Fprint(w, `{"skills":[{"name":"demo","description":"Demo skill","files":["SKILL.md"]}]}`)
		case "/.well-known/skills/index.json":
			fallbackRequests.Add(1)
			fmt.Fprint(w, `{"skills":[{"name":"demo","description":"Demo skill","files":["SKILL.md"]}]}`)
		case "/.well-known/agent-skills/demo/SKILL.md", "/.well-known/skills/demo/SKILL.md":
			fmt.Fprint(w, "---\nname: demo\ndescription: Demo skill\n---\n# Demo\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	skills, err := FetchAll(context.Background(), server.URL)
	if err != nil {
		t.Fatalf("FetchAll: %v", err)
	}
	if len(skills) != 1 {
		t.Fatalf("got %d skills, want 1", len(skills))
	}
	if got := indexRequests.Load(); got != 1 {
		t.Fatalf("agent-skills index requests = %d, want 1", got)
	}
	if got := fallbackRequests.Load(); got != 0 {
		t.Fatalf("fallback index requests = %d, want 0", got)
	}
}

func TestFetchAllFallsBackToSecondaryCandidate(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.URL.Path {
		case "/.well-known/agent-skills/index.json":
			http.NotFound(w, r)
		case "/.well-known/skills/index.json":
			fmt.Fprint(w, `{"skills":[{"name":"demo","description":"Demo skill","files":["SKILL.md"]}]}`)
		case "/.well-known/skills/demo/SKILL.md":
			fmt.Fprint(w, "---\nname: demo\ndescription: Demo skill\n---\n# Demo\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	skills, err := FetchAll(context.Background(), server.URL)
	if err != nil {
		t.Fatalf("FetchAll: %v", err)
	}
	if len(skills) != 1 || skills[0].Name != "demo" {
		t.Fatalf("unexpected skills: %+v", skills)
	}
	if got := requests.Load(); got != 3 {
		t.Fatalf("total requests = %d, want 3", got)
	}
}

func TestFetchAllV1ConcurrentAndDeterministicOrder(t *testing.T) {
	const skillCount = 6
	var sb strings.Builder
	sb.WriteString(`{"skills":[`)
	for i := 0; i < skillCount; i++ {
		if i > 0 {
			sb.WriteString(",")
		}
		fmt.Fprintf(&sb, `{"name":"skill-%d","description":"Skill %d","files":["SKILL.md","assets/a.txt","assets/b.txt"]}`, i, i)
	}
	sb.WriteString(`]}`)
	indexBody := sb.String()

	var inFlight, maxInFlight atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/agent-skills/index.json" {
			fmt.Fprint(w, indexBody)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/.well-known/agent-skills/skill-") {
			http.NotFound(w, r)
			return
		}
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(60 * time.Millisecond)
		inFlight.Add(-1)
		var idx int
		if _, err := fmt.Sscanf(r.URL.Path, "/.well-known/agent-skills/skill-%d/", &idx); err != nil {
			http.NotFound(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/SKILL.md") {
			fmt.Fprintf(w, "---\nname: skill-%d\ndescription: Skill %d\n---\n", idx, idx)
			return
		}
		fmt.Fprint(w, "asset")
	})
	server := httptest.NewServer(handler)
	defer server.Close()

	start := time.Now()
	skills, err := FetchAll(context.Background(), server.URL)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("FetchAll: %v", err)
	}
	if len(skills) != skillCount {
		t.Fatalf("got %d skills, want %d", len(skills), skillCount)
	}
	for i, skill := range skills {
		want := fmt.Sprintf("skill-%d", i)
		if skill.InstallName != want {
			t.Fatalf("skill[%d].InstallName = %q, want %q", i, skill.InstallName, want)
		}
		if string(skill.Files["assets/a.txt"]) != "asset" || string(skill.Files["assets/b.txt"]) != "asset" {
			t.Fatalf("skill[%d] missing assets: %+v", i, skill.Files)
		}
	}
	// Serial would be 18 requests * 60ms = 1080ms; bounded concurrency (8)
	// finishes in about 3 waves (~180ms). Allow generous headroom for CI.
	if elapsed > 600*time.Millisecond {
		t.Fatalf("concurrent fetch took %v, want well under serial 1080ms", elapsed)
	}
	if got := maxInFlight.Load(); got > maxConcurrentFetches {
		t.Fatalf("max in-flight requests = %d, want <= %d", got, maxConcurrentFetches)
	}
	if got := maxInFlight.Load(); got < 2 {
		t.Fatalf("max in-flight requests = %d, want concurrent execution", got)
	}
}

func TestFetchAllTimeoutApplies(t *testing.T) {
	original := httpClient
	defer func() { httpClient = original }()
	httpClient = &http.Client{Timeout: 50 * time.Millisecond}

	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer func() {
		close(release)
		server.Close()
	}()
	_ = release

	start := time.Now()
	skills, err := FetchAll(context.Background(), server.URL)
	elapsed := time.Since(start)
	if !errors.Is(err, errNoSkills) {
		t.Fatalf("FetchAll error = %v, want errNoSkills", err)
	}
	if len(skills) != 0 {
		t.Fatalf("got %d skills, want 0", len(skills))
	}
	if elapsed > time.Second {
		t.Fatalf("FetchAll took %v, want bounded by client timeout", elapsed)
	}
}

func TestNewHTTPClientConfiguration(t *testing.T) {
	client := newHTTPClient()
	if client.Timeout != httpTimeout || client.Timeout <= 0 {
		t.Fatalf("client.Timeout = %v, want %v", client.Timeout, httpTimeout)
	}
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("client.Transport is %T, want *http.Transport", client.Transport)
	}
	if transport.MaxIdleConnsPerHost <= 0 || transport.MaxIdleConns <= 0 {
		t.Fatalf("unexpected idle connection settings: %+v", transport)
	}
}

func BenchmarkFetchAllV1(b *testing.B) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/agent-skills/index.json":
			fmt.Fprint(w, `{"skills":[{"name":"demo","description":"Demo skill","files":["SKILL.md","assets/a.txt","assets/b.txt"]}]}`)
		case "/.well-known/agent-skills/demo/SKILL.md":
			fmt.Fprint(w, "---\nname: demo\ndescription: Demo skill\n---\n# Demo\n")
		case "/.well-known/agent-skills/demo/assets/a.txt", "/.well-known/agent-skills/demo/assets/b.txt":
			fmt.Fprint(w, "asset")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := FetchAll(ctx, server.URL); err != nil {
			b.Fatalf("FetchAll: %v", err)
		}
	}
}

