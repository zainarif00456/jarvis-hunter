//go:build !linux && !darwin && !windows

package input

import "errors"

func precheck() error            { return errors.New("input control is not supported on this operating system") }
func newDriver() (Driver, error) { return nil, precheck() }
