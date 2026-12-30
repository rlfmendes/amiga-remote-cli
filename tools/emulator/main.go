// Command emulator runs an emulated Amiga to use amirc on, until Ctrl-C:
//
//	go run ./tools/emulator
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/rlfmendes/amiga-remote-cli/internal/emulator"
)

func main() {
	addr := flag.String("listen", "127.0.0.1:5600", "`address` of the Amiga's serial port")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *addr); err != nil {
		fmt.Fprintln(os.Stderr, "emulator:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, addr string) error {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("%w (is another emulator running?)", err)
	}
	l.Close()

	name := "./amirc"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	build := exec.CommandContext(ctx, "go", "build", "-o", name, "./cmd/amirc")
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		return fmt.Errorf("building amirc, from the top folder of the repository: %w", err)
	}

	fmt.Println("Starting the Amiga...")
	a, err := emulator.Start(addr)
	if err != nil {
		return err
	}
	defer a.Stop()
	port := "tcp://" + addr
	for start := time.Now(); ; {
		if exec.CommandContext(ctx, name, "-p", port, "-m", "agent", "info").Run() == nil {
			break
		}
		if ctx.Err() != nil {
			return nil
		}
		select {
		case <-a.Done():
			return fmt.Errorf("FS-UAE ended:\n%s", a.Log())
		case <-time.After(time.Second):
		}
		if time.Since(start) > 90*time.Second {
			return fmt.Errorf("the Amiga does not answer. The end of FS-UAE's output:\n%s", a.Log())
		}
	}

	fmt.Printf(`The Amiga is running. In another terminal, in this folder:

    export AMIRC_PORT=%s
    %s info
    %[2]s tui
    %[2]s gui

One amirc can use it at a time. Press Ctrl-C here to end it; its files are then gone.
`, port, name)
	select {
	case <-ctx.Done():
		return nil
	case <-a.Done():
		if ctx.Err() != nil {
			return nil // Ctrl-C reaches FS-UAE too
		}
		return fmt.Errorf("FS-UAE ended:\n%s", a.Log())
	}
}
