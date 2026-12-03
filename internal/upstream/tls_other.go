//go:build !unix

package upstream

import "os"

func openNoFollow(path string) (*os.File, error) { return os.Open(path) }

func ownedByUs(os.FileInfo) bool { return true }
