//go:build linux

package usbpower

import (
	"fmt"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "usb-power-guard" {
		if err := Guard(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestHardwareGuardStartup(t *testing.T) {
	if os.Getenv("ROUTER_COT_TEST_MT3000_GUARD") != "1" {
		t.Skip("requires explicit opt-in on a GL-MT3000")
	}
	if !bound() {
		t.Fatal("refusing test: USB controller is not already bound")
	}
	c, err := New()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if !bound() {
		t.Fatal("USB controller is not bound after guard shutdown")
	}
}
