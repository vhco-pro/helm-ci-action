package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

var chartName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

type options struct {
	workspace, temporary, chart string
	release, namespace          string
	version, appVersion         string
	values, buildDependencies   string
}

type result struct {
	bundle, archive, sum string
}

func main() {
	cfg := options{
		workspace: os.Getenv("GITHUB_WORKSPACE"), temporary: os.Getenv("RUNNER_TEMP"),
		chart: os.Getenv("CHART_PATH"), release: os.Getenv("RELEASE_NAME"), namespace: os.Getenv("NAMESPACE"),
		version: os.Getenv("CHART_VERSION"), appVersion: os.Getenv("APP_VERSION"),
		values: os.Getenv("VALUES_FILES"), buildDependencies: os.Getenv("BUILD_DEPENDENCIES"),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if err := run(ctx, cfg, os.Getenv("GITHUB_OUTPUT")); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cfg options, output string) error {
	if output == "" {
		return errors.New("GITHUB_OUTPUT is required")
	}
	r, err := check(ctx, cfg)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(output, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "bundle=%s\narchive=%s\nsha256=%s\n", r.bundle, r.archive, r.sum)
	return errors.Join(err, f.Close())
}

func check(ctx context.Context, cfg options) (checked result, err error) {
	chart, err := within(cfg.workspace, cfg.chart)
	if err != nil {
		return result{}, fmt.Errorf("chart-path: %w", err)
	}
	metadata, err := os.ReadFile(filepath.Join(chart, "Chart.yaml"))
	if err != nil {
		return result{}, fmt.Errorf("read Chart.yaml: %w", err)
	}
	var info struct {
		Name string
		Type string
	}
	if err := yaml.Unmarshal(metadata, &info); err != nil {
		return result{}, fmt.Errorf("decode Chart.yaml: %w", err)
	}
	if !chartName.MatchString(info.Name) {
		return result{}, errors.New("Chart.yaml must have a lowercase OCI chart name")
	}
	if cfg.release == "" {
		cfg.release = info.Name
	}
	var values []string
	for line := range strings.Lines(cfg.values) {
		if path := strings.TrimSpace(line); path != "" {
			resolved, err := within(cfg.workspace, path)
			if err != nil {
				return result{}, fmt.Errorf("values-files: %w", err)
			}
			values = append(values, "--values", resolved)
		}
	}
	if cfg.namespace != "" {
		values = append(values, "--namespace", cfg.namespace)
	}
	if !filepath.IsAbs(cfg.temporary) {
		return result{}, errors.New("RUNNER_TEMP must be an absolute path")
	}
	bundle, err := os.MkdirTemp(cfg.temporary, "helm-ci-")
	if err != nil {
		return result{}, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(bundle))
		}
	}()
	switch cfg.buildDependencies {
	case "", "false":
	case "true":
		if _, err := os.Stat(filepath.Join(chart, "Chart.lock")); err != nil {
			return result{}, fmt.Errorf("build-dependencies requires Chart.lock: %w", err)
		}
		stage, err := os.MkdirTemp(cfg.temporary, "helm-dependencies-")
		if err != nil {
			return result{}, err
		}
		defer func() { _ = os.RemoveAll(stage) }()
		chartCopy := filepath.Join(stage, info.Name)
		if err := os.CopyFS(chartCopy, os.DirFS(chart)); err != nil {
			return result{}, err
		}
		if _, err := helm(ctx, "dependency", "build", "--skip-refresh", chartCopy); err != nil {
			return result{}, err
		}
		chart = chartCopy
	default:
		return result{}, errors.New("build-dependencies must be true or false")
	}
	args := []string{"package", chart, "--destination", bundle}
	if cfg.version != "" {
		args = append(args, "--version", cfg.version)
	}
	if cfg.appVersion != "" {
		args = append(args, "--app-version", cfg.appVersion)
	}
	if _, err := helm(ctx, args...); err != nil {
		return result{}, err
	}
	archives, err := filepath.Glob(filepath.Join(bundle, "*.tgz"))
	if err != nil || len(archives) != 1 {
		return result{}, errors.New("expected exactly one Helm archive")
	}
	archive := archives[0]
	if err := normalizeArchive(archive); err != nil {
		return result{}, fmt.Errorf("normalize chart archive: %w", err)
	}
	if report, err := helm(ctx, append([]string{"lint", "--strict", archive}, values...)...); err != nil {
		return result{}, err
	} else {
		fmt.Fprint(os.Stderr, string(report))
	}
	var manifests []byte
	if info.Type != "library" {
		manifests, err = helm(ctx, append([]string{"template", cfg.release, archive, "--include-crds"}, values...)...)
		if err != nil {
			return result{}, err
		}
		if err := verifyRender(manifests); err != nil {
			return result{}, err
		}
	}
	if err := os.WriteFile(filepath.Join(bundle, "manifest.yaml"), manifests, 0o600); err != nil {
		return result{}, err
	}
	data, err := os.ReadFile(archive)
	if err != nil {
		return result{}, err
	}
	sum := fmt.Sprintf("%x", sha256.Sum256(data))
	checksums := fmt.Sprintf("%s  %s\n%x  manifest.yaml\n", sum, filepath.Base(archive), sha256.Sum256(manifests))
	if err := os.WriteFile(filepath.Join(bundle, "checksums.txt"), []byte(checksums), 0o600); err != nil {
		return result{}, err
	}
	return result{bundle: bundle, archive: archive, sum: sum}, nil
}

func within(root, path string) (string, error) {
	if !filepath.IsAbs(root) || !filepath.IsLocal(path) {
		return "", errors.New("expected a workspace-relative path")
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	target, err := filepath.EvalSymlinks(filepath.Join(root, path))
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(root, target)
	if err != nil || !filepath.IsLocal(relative) {
		return "", errors.New("path leaves the workspace")
	}
	return target, nil
}

func helm(ctx context.Context, args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "helm", args...)
	cmd.Stderr = &stderr
	cmd.WaitDelay = 5 * time.Second
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("helm %s: %w\n%s%s", args[0], err, output, stderr.Bytes())
	}
	if stderr.Len() != 0 {
		fmt.Fprint(os.Stderr, stderr.String())
	}
	return output, nil
}

func verifyRender(rendered []byte) error {
	decoder := yaml.NewDecoder(bytes.NewReader(rendered))
	resources := 0
	for {
		var document map[string]any
		err := decoder.Decode(&document)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("rendered YAML: %w", err)
		}
		if len(document) == 0 {
			continue
		}
		for _, field := range []string{"apiVersion", "kind"} {
			if value, ok := document[field].(string); !ok || value == "" {
				return fmt.Errorf("rendered document %d requires %s", resources+1, field)
			}
		}
		resources++
	}
	return nil
}

// Helm tar entries can carry packaging timestamps. Normalize them before lint
// and render so a retry produces the same checked archive.
func normalizeArchive(path string) error {
	source, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = source.Close() }()
	input, err := gzip.NewReader(source)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()
	target, err := os.CreateTemp(filepath.Dir(path), "normalize-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(target.Name()) }()
	output := gzip.NewWriter(target)
	writeTar := tar.NewWriter(output)
	readTar := tar.NewReader(input)
	err = copyTar(readTar, writeTar)
	if err := errors.Join(err, writeTar.Close(), output.Close(), target.Close()); err != nil {
		return err
	}
	return os.Rename(target.Name(), path)
}

func copyTar(input *tar.Reader, output *tar.Writer) error {
	for {
		header, err := input.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		header.ModTime = time.Unix(0, 0)
		header.AccessTime = time.Time{}
		header.ChangeTime = time.Time{}
		for _, name := range []string{"mtime", "atime", "ctime"} {
			delete(header.PAXRecords, name)
		}
		if err := output.WriteHeader(header); err != nil {
			return err
		}
		if _, err := io.Copy(output, input); err != nil {
			return err
		}
	}
}
