//go:build !android

package platform

import "os"

func publishIdentity(from, to string) error            { return os.Link(from, to) }
func publishFile(root *os.Root, from, to string) error { return root.Link(from, to) }
