// Command eve-sde-pack builds data/sde.pack from a release of the SDE API
// (sde.evetech.net): every table, every record, as CCP publishes them.
//
// The pack only depends on the release, so building the same release
// twice gives the same bytes. When the new pack equals the one already in
// the output directory, the file is left alone and the container build
// reuses its layer.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/dedo1911/eve-sde-server/internal/pack"
	"github.com/dedo1911/eve-sde-server/internal/sdeapi"
)

var version = "dev"

// Manifest is the build record next to the pack. The Taskfile reads it to
// name the image; the server reads the release from the pack itself.
type Manifest struct {
	SDERelease     string    `json:"sde_release"`
	SDEBuild       int64     `json:"sde_build"`
	SDEReleaseDate string    `json:"sde_release_date"`
	GeneratedAt    time.Time `json:"generated_at"`
	PackSHA256     string    `json:"pack_sha256"`
	PackBytes      int64     `json:"pack_bytes"`
	Tables         int       `json:"tables"`
	Records        int       `json:"records"`
}

func main() {
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		out         = flag.String("out", "data", "output directory for sde.pack and manifest.json")
		release     = flag.String("release", "", "SDE API release to build, such as 20261124T110633Z (default: the latest)")
		baseURL     = flag.String("base-url", sdeapi.DefaultBaseURL, "SDE API release list")
		check       = flag.Bool("check", false, "only compare the release in -out with the latest one")
		concurrency = flag.Int("concurrency", 8, "tables downloaded at once")
		userAgent   = flag.String("user-agent", "eve-sde-pack/"+version+" (+https://github.com/dedo1911/eve-sde-server)", "User-Agent sent to the SDE API")
	)
	flag.Parse()
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client := &sdeapi.Client{
		HTTP:      &http.Client{Timeout: 5 * time.Minute},
		UserAgent: *userAgent,
		BaseURL:   *baseURL,
	}
	packPath := filepath.Join(*out, "sde.pack")
	manifestPath := filepath.Join(*out, "manifest.json")

	if *check {
		return runCheck(ctx, client, manifestPath)
	}

	start := time.Now()
	rel, err := client.Release(ctx, *release)
	if err != nil {
		return err
	}
	slog.Info("release", "release", rel.Release, "build", rel.BuildNumber, "date", rel.ReleaseDate, "tables", len(rel.Tables))
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(*out, ".sde-*.pack")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()

	names := make([]string, 0, len(rel.Tables))
	for name := range rel.Tables {
		names = append(names, name)
	}
	slices.Sort(names)

	w := pack.NewWriter(tmp, pack.Release{Release: rel.Release, BuildNumber: rel.BuildNumber, ReleaseDate: rel.ReleaseDate})
	records, err := download(ctx, client, rel, names, *concurrency, func(t pack.TableInput) error {
		slog.Info("table", "name", t.Name, "key", t.Key, "records", len(t.Records))
		return w.Add(t)
	})
	if err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	sum, size, err := fileSHA256(tmp.Name())
	if err != nil {
		return err
	}

	report(packPath, tmp.Name())
	prevSum, _, _ := fileSHA256(packPath)
	if prevSum == sum {
		slog.Info("pack unchanged, keeping the file", "path", packPath)
	} else {
		if err := os.Chmod(tmp.Name(), 0o644); err != nil {
			return err
		}
		if err := os.Rename(tmp.Name(), packPath); err != nil {
			return err
		}
	}
	m := Manifest{
		SDERelease:     rel.Release,
		SDEBuild:       rel.BuildNumber,
		SDEReleaseDate: rel.ReleaseDate,
		GeneratedAt:    time.Now().UTC().Truncate(time.Second),
		PackSHA256:     sum,
		PackBytes:      size,
		Tables:         len(names),
		Records:        records,
	}
	if err := writeJSON(manifestPath, m); err != nil {
		return err
	}
	slog.Info("done", "pack", packPath, "bytes", size, "sha256", sum[:12], "records", records,
		"took", time.Since(start).Round(time.Millisecond))
	return nil
}

// download fetches the tables concurrently and hands them to add in the
// order of names, as the pack writer needs.
func download(ctx context.Context, c *sdeapi.Client, rel *sdeapi.Release, names []string, concurrency int, add func(pack.TableInput) error) (int, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		t   pack.TableInput
		err error
	}
	slots := make([]chan result, len(names))
	for i := range slots {
		slots[i] = make(chan result, 1)
	}
	sem := make(chan struct{}, max(1, concurrency))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() {
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				slots[i] <- result{err: ctx.Err()}
				return
			}
			defer func() { <-sem }()
			t, err := c.Table(ctx, rel, name)
			slots[i] <- result{t, err}
		})
	}
	defer wg.Wait()
	records := 0
	for i := range names {
		r := <-slots[i]
		if r.err != nil {
			return 0, r.err
		}
		if err := add(r.t); err != nil {
			return 0, err
		}
		records += len(r.t.Records)
	}
	return records, nil
}

// report logs how the new pack differs from the previous one, table by
// table, so a release bump shows what moved.
func report(prevPath, nextPath string) {
	prev, err := pack.Open(prevPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("previous pack unreadable", "path", prevPath, "err", err)
		}
		return
	}
	defer prev.Close()
	next, err := pack.Open(nextPath)
	if err != nil {
		return
	}
	defer next.Close()
	slog.Info("previous pack", "release", prev.Release.Release, "build", prev.BuildNumber)
	for _, t := range next.Tables() {
		p, ok := prev.Table(t.Name)
		switch {
		case !ok:
			slog.Info("table added", "name", t.Name, "records", t.Count)
		case p.Key != t.Key || p.Kind != t.Kind:
			slog.Warn("table key changed", "name", t.Name, "was", p.Key+"/"+string(p.Kind), "now", t.Key+"/"+string(t.Kind))
		case p.Version != t.Version:
			slog.Info("table changed", "name", t.Name, "records_was", p.Count, "records", t.Count)
		}
	}
	for _, p := range prev.Tables() {
		if _, ok := next.Table(p.Name); !ok {
			slog.Warn("table removed", "name", p.Name, "records_was", p.Count)
		}
	}
}

func runCheck(ctx context.Context, c *sdeapi.Client, manifestPath string) error {
	latest, err := c.Release(ctx, "")
	if err != nil {
		return err
	}
	var m Manifest
	b, err := os.ReadFile(manifestPath)
	if err == nil {
		err = json.Unmarshal(b, &m)
	}
	if err != nil {
		fmt.Printf("local:  none (%v)\n", err)
	} else {
		fmt.Printf("local:  %s (build %d, %s)\n", m.SDERelease, m.SDEBuild, m.SDEReleaseDate)
	}
	fmt.Printf("latest: %s (build %d, %s)\n", latest.Release, latest.BuildNumber, latest.ReleaseDate)
	if m.SDERelease == latest.Release {
		fmt.Println("up to date")
	} else {
		fmt.Println("a newer release exists: run task pack")
	}
	return nil
}

func fileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".manifest-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
