//go:build linux

// Package usbpower controls the GL-MT3000 USB host controller.
package usbpower

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	device  = "11200000.usb"
	driver  = "/sys/bus/platform/drivers/xhci-mtk"
	devpath = "/sys/bus/platform/devices/" + device
)

// Controller owns an exclusive lock and a separate crash recovery process.
type Controller struct {
	lock      *os.File
	pipe      io.WriteCloser
	guardDone chan struct{}
	guardErr  error
	regulator string
}

func bound() bool {
	path, err := filepath.EvalSymlinks(filepath.Join(devpath, "driver"))
	return err == nil && path == driver
}

func writeControl(action string) error {
	if err := os.WriteFile(filepath.Join(driver, action), []byte(device), 0); err != nil {
		return fmt.Errorf("USB controller %s: %w", action, err)
	}
	return nil
}

// Restore rebinds the controller if it is unbound.
func Restore() error {
	if bound() {
		return nil
	}
	if err := writeControl("bind"); err != nil {
		if bound() {
			return nil
		}
		return err
	}
	if !bound() {
		return errors.New("USB controller did not rebind")
	}
	return nil
}

// New validates the hardware and starts a watchdog before any power change.
func New() (*Controller, error) {
	b, err := os.ReadFile("/proc/device-tree/compatible")
	if err != nil || !strings.Contains("\x00"+string(b), "\x00glinet,gl-mt3000\x00") {
		return nil, errors.New("USB power cycling requires a GL-MT3000 device tree")
	}
	if _, err := os.Stat(devpath); err != nil {
		return nil, fmt.Errorf("USB controller unavailable: %w", err)
	}
	lock, err := os.OpenFile("/var/lock/router-cot-usb-power.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("USB power lock: %w", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("USB power lock: %w", err)
	}
	if err := Restore(); err != nil {
		lock.Close()
		return nil, err
	}
	regulators, err := filepath.Glob("/sys/class/regulator/regulator.*")
	if err != nil {
		lock.Close()
		return nil, err
	}
	regulator := ""
	for _, path := range regulators {
		name, readErr := os.ReadFile(filepath.Join(path, "name"))
		if readErr != nil {
			lock.Close()
			return nil, fmt.Errorf("read USB regulator name: %w", readErr)
		}
		if strings.TrimSpace(string(name)) == "usb_vbus" {
			if regulator != "" {
				lock.Close()
				return nil, errors.New("multiple USB VBUS regulators")
			}
			regulator = path
		}
	}
	if regulator == "" {
		lock.Close()
		return nil, errors.New("USB VBUS regulator not found")
	}
	if _, err := os.Stat(filepath.Join(regulator, "consumer:platform:"+device)); err != nil {
		lock.Close()
		return nil, fmt.Errorf("USB controller is not a consumer of usb_vbus: %w", err)
	}
	if err := checkState(regulator, "enabled"); err != nil {
		lock.Close()
		return nil, err
	}
	cmd := exec.Command("/proc/self/exe", "usb-power-guard")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stderr = os.Stderr
	cmd.ExtraFiles = []*os.File{lock}
	pipe, err := cmd.StdinPipe()
	if err != nil {
		lock.Close()
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		pipe.Close()
		lock.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		pipe.Close()
		lock.Close()
		return nil, fmt.Errorf("start USB recovery guard: %w", err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "ready\n" {
		pipe.Close()
		cmd.Wait()
		lock.Close()
		return nil, fmt.Errorf("USB recovery guard failed to start: %v", err)
	}
	c := &Controller{lock: lock, pipe: pipe, guardDone: make(chan struct{}), regulator: regulator}
	go func() {
		c.guardErr = cmd.Wait()
		close(c.guardDone)
	}()
	return c, nil
}

// Off unbinds the host controller, removing power from the entire USB port.
func (c *Controller) Off() error {
	if !bound() {
		return errors.New("USB controller already unbound")
	}
	select {
	case <-c.guardDone:
		return errors.New("USB recovery guard exited")
	default:
	}
	if err := writeControl("unbind"); err != nil {
		return err
	}
	if bound() {
		return errors.New("USB controller remained bound")
	}
	return checkState(c.regulator, "disabled")
}

func (c *Controller) On() error {
	if err := Restore(); err != nil {
		return err
	}
	return checkState(c.regulator, "enabled")
}

func checkState(regulator, want string) error {
	state, err := os.ReadFile(filepath.Join(regulator, "state"))
	if err != nil {
		return fmt.Errorf("read USB regulator state: %w", err)
	}
	if got := strings.TrimSpace(string(state)); got != want {
		return fmt.Errorf("USB regulator state is %q, want %q", got, want)
	}
	return nil
}

// Done closes if the independent recovery process exits unexpectedly.
func (c *Controller) Done() <-chan struct{} { return c.guardDone }

// Close requests recovery, waits for the guard and releases ownership.
func (c *Controller) Close() error {
	restoreErr := Restore()
	if restoreErr == nil {
		restoreErr = checkState(c.regulator, "enabled")
	}
	err := c.pipe.Close()
	<-c.guardDone
	lockErr := c.lock.Close()
	return errors.Join(restoreErr, err, c.guardErr, lockErr)
}

// Guard waits for the owning process to close its pipe, including on crash.
func Guard() error {
	fmt.Println("ready")
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		return err
	}
	return Restore()
}
