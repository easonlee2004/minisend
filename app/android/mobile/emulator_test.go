package mobile_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"minisend/packages/core"
	"minisend/packages/platform"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestEmulatorRoundTrip requires an explicitly selected emulator with both APKs installed.
func TestEmulatorRoundTrip(t *testing.T) {
	serial := os.Getenv("MINISEND_EMULATOR")
	if !strings.HasPrefix(serial, "emulator-") {
		t.Skip("set MINISEND_EMULATOR to an emulator serial")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	adb := func(args ...string) string {
		out, err := exec.CommandContext(ctx, "adb", append([]string{"-s", serial}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("adb: %v %s", err, out)
		}
		return string(out)
	}
	l, err := net.Listen("tcp4", "127.0.0.1:53832")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	adb("forward", "--no-rebind", "tcp:53831", "tcp:53831")
	defer adb("forward", "--remove", "tcp:53831")
	adb("reverse", "--no-rebind", "tcp:53832", "tcp:53832")
	defer adb("reverse", "--remove", "tcp:53832")
	dir := t.TempDir()
	cert, err := platform.Identity(dir)
	if err != nil {
		t.Fatal(err)
	}
	folder, err := platform.OpenFolder(dir, "rename")
	if err != nil {
		t.Fatal(err)
	}
	defer folder.Close()
	ready := make(chan struct{}, 1)
	peer := core.New("Windows MiniSend", 53832, cert, folder, func(e core.Event) {
		switch e.Kind {
		case "request":
			e.Reply <- len(e.Files) == 1 && e.Files[0].Name == "roundtrip.bin" && e.Total == 1<<20
		case "completed":
			if e.Direction == "receive" {
				ready <- struct{}{}
			}
		}
	})
	serverCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- peer.Serve(serverCtx, l) }()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	const pkg = "com.github.easonlee.minisend"
	test := exec.CommandContext(ctx, "adb", "-s", serial, "shell", "am", "instrument", "-w", "-e", "windows", "yes", "-e", "class", pkg+".BridgeTest#windowsRoundTrip", pkg+".test/androidx.test.runner.AndroidJUnitRunner")
	result := make(chan string, 1)
	go func() { out, _ := test.CombinedOutput(); result <- string(out) }()
	select {
	case out := <-result:
		t.Fatal(out)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-ready:
	}
	path := filepath.Join(dir, "roundtrip.bin")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	expected := make([]byte, 1<<20)
	for i := range expected {
		expected[i] = byte(i)
	}
	if !bytes.Equal(data, expected) {
		t.Fatal("Windows payload mismatch")
	}
	t.Logf("Windows received %d bytes SHA-256 %x", len(data), sha256.Sum256(data))
	sources, err := platform.Sources([]string{path})
	if err != nil {
		t.Fatal(err)
	}
	if err = peer.Send(ctx, core.Transfer{Target: "127.0.0.1:53831", Files: sources}).Err; err != nil {
		t.Fatal(err)
	}
	out := <-result
	if !strings.Contains(out, "OK (1 test)") {
		t.Fatal(out)
	}
	t.Log("Android verified returned file size and SHA-256")
}
