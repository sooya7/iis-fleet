package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
)

func quiet(c *exec.Cmd)                              {}
func protect(data []byte, save bool) ([]byte, error) { return nil, errors.New("仅 Windows 可用") }
func setStartup(v bool) error                        { return errors.New("仅 Windows 可用") }
func activateExisting() bool                         { return false }
func alert(s string)                                 { fmt.Println(s) }
func openFolder(s string) error                      { return nil }
func appDir() string {
	d := os.Getenv("FLEET_TEST_DIR")
	if d == "" {
		d, _ = os.MkdirTemp("", "fleet-dev")
	}
	return d
}
func showApp(a *App, url string) {
	fmt.Println(url)
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt, syscall.SIGTERM)
	<-c
}
func browse() (string, error) { return "", errors.New("可直接填入本机路径") }

func nativeCmd(ctx context.Context, bin string, args []string) (*exec.Cmd, error) {
	return exec.CommandContext(ctx, bin, args...), nil
}
