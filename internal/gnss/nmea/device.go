package nmea

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Device describes a candidate serial device and the USB device behind it.
//
// Why this exists: OpenWrt has no udev, so /dev/serial/by-id does not exist.
// The desktop-Linux habit of referring to a receiver by its stable by-id path
// simply does not work here, and bare /dev/ttyACM0 is not stable across
// replug when more than one ACM device is present. We therefore resolve the
// USB identity ourselves by walking sysfs, which needs no extra packages.
type Device struct {
	Path         string // e.g. /dev/ttyACM0
	Name         string // e.g. ttyACM0
	VendorID     string // lowercase hex, e.g. "1546"
	ProductID    string // lowercase hex, e.g. "01a7"
	Manufacturer string
	Product      string
	Serial       string
	USBPath      string // e.g. 1-1
}

// VIDPID returns the canonical "vvvv:pppp" form.
func (d Device) VIDPID() string {
	if d.VendorID == "" || d.ProductID == "" {
		return ""
	}
	return d.VendorID + ":" + d.ProductID
}

func (d Device) String() string {
	s := d.Path
	if v := d.VIDPID(); v != "" {
		s += " (" + v
		if d.Product != "" {
			s += " " + d.Product
		}
		s += ")"
	}
	return s
}

const (
	sysTTY = "/sys/class/tty"
	devDir = "/dev"
)

// knownGNSS maps USB IDs we have actually confirmed to a human label.
//
// This is a labelling aid for logs and an ordering hint, never a gate: an
// unlisted receiver must still work when the user names its device path.
var knownGNSS = map[string]string{
	"1546:01a7": "u-blox 7 GPS/GNSS Receiver", // confirmed on GL-MT3000
	"1546:01a8": "u-blox 8",
	"1546:01a9": "u-blox 9",
}

// ListSerialDevices enumerates tty devices that have a USB device behind them.
//
// Devices with no USB parent (serial consoles, virtual terminals) are skipped,
// which on this hardware removes ttyS0 and the ttyMSM/ttyn noise.
func ListSerialDevices() ([]Device, error) {
	entries, err := os.ReadDir(sysTTY)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", sysTTY, err)
	}
	var out []Device
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "ttyACM") && !strings.HasPrefix(name, "ttyUSB") {
			continue
		}
		d, err := describe(name)
		if err != nil {
			continue
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func describe(name string) (Device, error) {
	d := Device{Name: name, Path: filepath.Join(devDir, name)}

	// /sys/class/tty/ttyACM0/device is a symlink to the USB *interface*
	// (e.g. 1-1:1.0). The identity attributes live on its parent, the USB
	// device itself (1-1).
	link, err := filepath.EvalSymlinks(filepath.Join(sysTTY, name, "device"))
	if err != nil {
		return d, err
	}
	usbDev := filepath.Dir(link)

	// Walk up until we find a directory carrying idVendor. For a composite
	// device the interface may be nested deeper than one level.
	for i := 0; i < 4; i++ {
		if _, err := os.Stat(filepath.Join(usbDev, "idVendor")); err == nil {
			break
		}
		parent := filepath.Dir(usbDev)
		if parent == usbDev || parent == "/" {
			return d, fmt.Errorf("no USB parent for %s", name)
		}
		usbDev = parent
	}

	d.USBPath = filepath.Base(usbDev)
	d.VendorID = strings.ToLower(readAttr(usbDev, "idVendor"))
	d.ProductID = strings.ToLower(readAttr(usbDev, "idProduct"))
	d.Manufacturer = readAttr(usbDev, "manufacturer")
	d.Product = readAttr(usbDev, "product")
	d.Serial = readAttr(usbDev, "serial")
	if d.Product == "" {
		if label, ok := knownGNSS[d.VIDPID()]; ok {
			d.Product = label
		}
	}
	if d.VendorID == "" || d.ProductID == "" {
		return d, fmt.Errorf("%s: missing USB identity", name)
	}
	return d, nil
}

func readAttr(dir, attr string) string {
	b, err := os.ReadFile(filepath.Join(dir, attr))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// Selector picks a serial device.
//
// Exactly one of the fields should normally be set. Precedence is Path, then
// VIDPID, then Serial, then "first known GNSS receiver".
type Selector struct {
	Path   string // explicit device path; used verbatim, no sysfs needed
	VIDPID string // "1546:01a7"
	Serial string // USB iSerial, when the receiver provides one
}

// Resolve returns the device matching the selector.
//
// An explicit Path is honoured even if sysfs says nothing about it, so an
// unusual receiver, a pty under test, or a FIFO can always be used.
func Resolve(sel Selector) (Device, error) {
	if sel.Path != "" {
		name := filepath.Base(sel.Path)
		if d, err := describe(name); err == nil {
			d.Path = sel.Path
			return d, nil
		}
		return Device{Path: sel.Path, Name: name}, nil
	}

	devices, err := ListSerialDevices()
	if err != nil {
		return Device{}, err
	}
	if len(devices) == 0 {
		return Device{}, fmt.Errorf("no USB serial devices under %s", sysTTY)
	}

	want := strings.ToLower(strings.TrimSpace(sel.VIDPID))
	if want != "" {
		for _, d := range devices {
			if d.VIDPID() == want {
				return d, nil
			}
		}
		return Device{}, fmt.Errorf("no serial device with USB id %s (saw %s)", want, summarize(devices))
	}

	if sel.Serial != "" {
		for _, d := range devices {
			if d.Serial == sel.Serial {
				return d, nil
			}
		}
		return Device{}, fmt.Errorf("no serial device with iSerial %q (saw %s)", sel.Serial, summarize(devices))
	}

	for _, d := range devices {
		if _, ok := knownGNSS[d.VIDPID()]; ok {
			return d, nil
		}
	}

	// Refuse to guess between several unknown devices. Opening the wrong
	// serial port can disrupt whatever else is using it, and SPEC §6 asks us
	// to avoid competing serial readers.
	if len(devices) == 1 {
		return devices[0], nil
	}
	return Device{}, fmt.Errorf("several USB serial devices and none is a known GNSS receiver; set a device path or USB id (saw %s)", summarize(devices))
}

func summarize(devices []Device) string {
	parts := make([]string, 0, len(devices))
	for _, d := range devices {
		parts = append(parts, d.String())
	}
	return strings.Join(parts, ", ")
}
