//go:build !linux

package pack

import "errors"

// Resident is only available on Linux.
func (p *Pack) Resident() (int64, error) { return 0, errors.ErrUnsupported }
