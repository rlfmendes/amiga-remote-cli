package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/emulator"
)

// emulate uses the checked-in amircd on an emulated Amiga through amirc.
func emulate() error {
	tmp, err := os.MkdirTemp("", "amirc-ci-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	amirc := filepath.Join(tmp, "amirc")
	if runtime.GOOS == "windows" {
		amirc += ".exe"
	}
	if err := goTool(nil, "build", "-o", amirc, "./cmd/amirc"); err != nil {
		return err
	}
	port, err := freePort()
	if err != nil {
		return err
	}
	a, err := emulator.Start(port)
	if err != nil {
		return err
	}
	defer a.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	if err := useAmiga(ctx, tmp, amirc, "tcp://"+port); err != nil {
		return fmt.Errorf("%w\nThe end of FS-UAE's output:\n%s", err, a.Log())
	}
	return nil
}

// useAmiga copies a file there and back, runs a command and takes a screenshot.
func useAmiga(ctx context.Context, tmp, amirc, port string) error {
	call := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, amirc, append([]string{"-p", port, "-m", "agent"}, args...)...)
		cmd.Dir = tmp
		var out, progress bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &progress
		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("amirc %s: %w\n%s%s", strings.Join(args, " "), err, out.Bytes(), progress.Bytes())
		}
		return out.String(), nil
	}

	info, err := call("info")
	for start := time.Now(); err != nil && time.Since(start) < 90*time.Second && ctx.Err() == nil; {
		time.Sleep(time.Second)
		info, err = call("info")
	}
	if err != nil {
		return fmt.Errorf("the emulated Amiga did not answer: %w", err)
	}
	fmt.Print(info)

	sent := make([]byte, 10000)
	rand.New(rand.NewSource(1)).Read(sent)
	if err := os.WriteFile(filepath.Join(tmp, "sent"), sent, 0o644); err != nil {
		return err
	}
	if _, err := call("put", "sent", "RAM:copy"); err != nil {
		return err
	}
	if _, err := call("get", "RAM:copy", "received"); err != nil {
		return err
	}
	received, err := os.ReadFile(filepath.Join(tmp, "received"))
	if err != nil {
		return err
	}
	if !bytes.Equal(sent, received) {
		return errors.New("a file came back from the Amiga changed")
	}
	fmt.Println("ok: copy a file there and back")

	// Echo is built into the ROM; the boot disk has no commands.
	out, err := call("run", "Echo hello from the Amiga")
	if err != nil {
		return err
	}
	if !strings.Contains(out, "hello from the Amiga") {
		return fmt.Errorf("the Echo command printed %q", out)
	}
	fmt.Println("ok: run a command")

	if _, err := call("screenshot", "screen.png"); err != nil {
		return err
	}
	fmt.Println("ok: take a screenshot")
	return nil
}

func freePort() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer l.Close()
	return l.Addr().String(), nil
}
