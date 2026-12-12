//go:build !linux

package usbpower

import "errors"

type Controller struct{}

func New() (*Controller, error) {
	return nil, errors.New("USB power cycling requires Linux on a GL-MT3000")
}
func (*Controller) Off() error            { return errors.New("unsupported") }
func (*Controller) On() error             { return errors.New("unsupported") }
func (*Controller) Done() <-chan struct{} { return nil }
func (*Controller) Close() error          { return nil }
func Guard() error                        { return errors.New("unsupported") }
