// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

package fskit

import (
	"context"
	"syscall"

	"bazil.org/fuse"
	"bazil.org/fuse/fs"
)

const quarantine = "com.apple.quarantine"

type quarantineHandler interface {
	HandlesQuarantine() bool
	fs.NodeGetxattrer
	fs.NodeSetxattrer
	fs.NodeRemovexattrer
}

// Delegate quarantine to the same node handlers as kbfuse. FSKit routes
// other attributes to macOS's AppleDouble implementation.
func xattr(ctx context.Context, n fs.Node, r request, out *response) error {
	if r.Op != "listxattr" && r.Xattr != quarantine {
		return syscall.ENOTSUP
	}
	h, ok := n.(quarantineHandler)
	if !ok || !h.HandlesQuarantine() {
		if r.Op == "listxattr" {
			return nil
		}
		return syscall.ENOTSUP
	}

	get := func() ([]byte, error) {
		var resp fuse.GetxattrResponse
		err := h.Getxattr(ctx, &fuse.GetxattrRequest{Name: quarantine}, &resp)
		return resp.Xattr, err
	}
	switch r.Op {
	case "listxattr":
		_, err := get()
		switch errno(err) {
		case 0:
			out.Xattrs = []string{quarantine}
		case syscall.ENOATTR, syscall.ENOTSUP:
		default:
			return err
		}
		return nil
	case "getxattr":
		value, err := get()
		out.Data = value
		return err
	}

	switch r.Policy {
	case "create":
		if _, err := get(); err == nil {
			return syscall.EEXIST
		} else if errno(err) != syscall.ENOATTR {
			return err
		}
	case "replace", "delete":
		if _, err := get(); err != nil {
			return err
		}
		if r.Policy == "delete" {
			return h.Removexattr(ctx, &fuse.RemovexattrRequest{Name: quarantine})
		}
	case "set":
	default:
		return syscall.EINVAL
	}
	if r.Data == nil {
		return syscall.EINVAL
	}
	if len(r.Data) > 8<<20 {
		return syscall.E2BIG
	}
	return h.Setxattr(ctx, &fuse.SetxattrRequest{Name: quarantine, Xattr: r.Data})
}
