//go:build !darwin && !linux

package node

import (
	"errors"
	"net"
)

func peerUID(net.Conn) (int, error) { return 0, errors.New("peer credentials unsupported") }
