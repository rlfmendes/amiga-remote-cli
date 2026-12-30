// Command ci runs the checks of the CI workflow, on any computer with Go:
//
//	go run ./tools/ci              everything that only needs Go
//	go run ./tools/ci all          that, and the Amiga side, for the dev container
//	go run ./tools/ci test build   just these steps
//
// The workflow calls the same steps, so change them here and not there.
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

type step struct {
	name, about string
	run         func() error
}

var steps = []step{
	{"vet", "go vet for this system", func() error { return goTool(nil, "vet", "./...") }},
	{"test", "go test on this system", func() error { return goTool(nil, "test", "./...") }},
	{"cross-vet", "go vet for the other systems, whose tests cannot run here", crossVet},
	{"build", "build amirc for every system into dist", build},
	{"amiga", "rebuild amircd and compare it with the checked-in one", amiga},
	{"emulator", "use the checked-in amircd on an emulated Amiga", emulate},
}

var targets = []string{
	"windows/amd64", "windows/arm64",
	"linux/amd64", "linux/arm64",
	"darwin/amd64", "darwin/arm64",
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		args = []string{"vet", "test", "cross-vet", "build"}
	} else if len(args) == 1 && args[0] == "all" {
		args = nil
		for _, s := range steps {
			args = append(args, s.name)
		}
	}
	var todo []step
	for _, a := range args {
		i := slices.IndexFunc(steps, func(s step) bool { return s.name == a })
		if i < 0 {
			usage(a)
		}
		todo = append(todo, steps[i])
	}
	if err := toRoot(); err != nil {
		fmt.Fprintln(os.Stderr, "ci:", err)
		os.Exit(1)
	}

	var failed []string
	for _, s := range todo {
		fmt.Printf("=== %s: %s\n", s.name, s.about)
		start := time.Now()
		result := "ok"
		if err := s.run(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			failed = append(failed, s.name)
			result = "FAILED"
		}
		fmt.Printf("--- %s: %s (%.1fs)\n\n", s.name, result, time.Since(start).Seconds())
	}
	if len(failed) > 0 {
		fmt.Println("Failed:", strings.Join(failed, ", "))
		os.Exit(1)
	}
	fmt.Println("All steps passed.")
}

func usage(arg string) {
	out, code := os.Stderr, 2
	if strings.TrimLeft(arg, "-") == "h" || strings.TrimLeft(arg, "-") == "help" {
		out, code = os.Stdout, 0
	} else {
		fmt.Fprintf(out, "ci: there is no step %q\n", arg)
	}
	fmt.Fprintln(out, "Usage: go run ./tools/ci [all | step ...]\nWithout a step it runs those that only need Go: all but amiga and emulator. Steps:")
	for _, s := range steps {
		fmt.Fprintf(out, "  %-10s %s\n", s.name, s.about)
	}
	os.Exit(code)
}

// toRoot changes to the directory of go.mod.
func toRoot() error {
	out, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		return fmt.Errorf("go env GOMOD: %w", err)
	}
	mod := strings.TrimSpace(string(out))
	if filepath.Base(mod) != "go.mod" {
		return errors.New("run this inside the repository")
	}
	return os.Chdir(filepath.Dir(mod))
}

func run(env []string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", strings.Join(append(append([]string{}, env...), cmd.Args...), " "), err)
	}
	return nil
}

func goTool(env []string, args ...string) error { return run(env, "go", args...) }

func crossVet() error {
	var errs []error
	for _, system := range []string{"windows", "linux", "darwin"} {
		if system != runtime.GOOS {
			fmt.Println(system)
			errs = append(errs, goTool([]string{"CGO_ENABLED=0", "GOOS=" + system, "GOARCH=amd64"}, "vet", "./..."))
		}
	}
	return errors.Join(errs...)
}

func build() error {
	var errs []error
	for _, target := range targets {
		system, arch, _ := strings.Cut(target, "/")
		out := "dist/amirc-" + system + "-" + arch
		if system == "windows" {
			out += ".exe"
		}
		fmt.Println(out)
		errs = append(errs, goTool([]string{"CGO_ENABLED=0", "GOOS=" + system, "GOARCH=" + arch},
			"build", "-trimpath", "-ldflags=-s -w", "-o", out, "./cmd/amirc"))
	}
	// The licenses of the libraries ask for their texts to go with the programs.
	for _, name := range []string{"LICENSE", "THIRD_PARTY_LICENSES.txt"} {
		data, err := os.ReadFile(name)
		if err == nil {
			err = os.WriteFile(filepath.Join("dist", name), data, 0o644)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// amiga runs amiga/build.sh on a copy, so the working tree stays as it is.
func amiga() error {
	need := []string{"sh", "python3", "xdftool"}
	if os.Getenv("CROSS") == "" {
		need = append(need, "docker")
	}
	for _, tool := range need {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("%s is missing; the dev container has all that this step needs (see README.md)", tool)
		}
	}
	// Below the repository, since Docker cannot always reach the system's
	// temporary directory.
	if err := os.MkdirAll("dist", 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("dist", "amiga-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := os.CopyFS(filepath.Join(tmp, "amiga"), os.DirFS("amiga")); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(tmp, "internal", "wack"), 0o755); err != nil {
		return err
	}
	if err := run(nil, "sh", filepath.Join(tmp, "amiga", "build.sh")); err != nil {
		return err
	}

	var errs []error
	for _, name := range []string{
		"internal/agentbin/amircd", "internal/agentbin/amircd.adf.gz",
		"internal/wack/loader1.bin", "internal/wack/loader2.bin",
	} {
		built, err := contents(filepath.Join(tmp, name))
		if err != nil {
			return err
		}
		checkedIn, err := contents(name)
		if err != nil {
			return err
		}
		if bytes.Equal(built, checkedIn) {
			fmt.Println("same:", name)
		} else {
			errs = append(errs, fmt.Errorf("%s does not match its source; run amiga/build.sh and commit the result", name))
		}
	}
	return errors.Join(errs...)
}

// contents reads a file. Of a disk image it leaves out what differs each time
// it is made.
func contents(name string) ([]byte, error) {
	data, err := os.ReadFile(name)
	if err != nil || !strings.HasSuffix(name, ".gz") {
		return data, err
	}
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if data, err = io.ReadAll(r); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	clearDates(data)
	return data, nil
}

// clearDates blanks the dates, and the checksums over them, in the root, file
// and directory blocks of an AmigaDOS disk image.
func clearDates(disk []byte) {
	const size, header = 512, 2
	root := len(disk) / size / 2
	for n := 0; (n+1)*size <= len(disk); n++ {
		block := disk[n*size : (n+1)*size]
		if binary.BigEndian.Uint32(block) != header {
			continue
		}
		if n != root && binary.BigEndian.Uint32(block[4:]) != uint32(n) {
			continue // not a header: those hold their own number
		}
		clear(block[20:24])   // checksum
		clear(block[420:432]) // changed
		if n == root {
			clear(block[472:496]) // disk changed, disk made
		}
	}
}
