// Copyright 2021 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package localfilereader provides utility functions for reading files and permissions from the local filesystem.
package localfilereader

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/google/localtoast/scanapi"
	apb "github.com/google/localtoast/scannerlib/proto/api_go_proto"
)

// Flags for special UNIX permission bits.
const (
	SetuidFlag = 04000
	SetgidFlag = 02000
	StickyFlag = 01000
)

var (
	userIDLookup = newCachedIDLookup(func(id int) (string, error) {
		usr, err := user.LookupId(strconv.Itoa(id))
		if err != nil {
			return "", err
		}
		return usr.Username, nil
	})
	groupIDLookup = newCachedIDLookup(func(id int) (string, error) {
		grp, err := user.LookupGroupId(strconv.Itoa(id))
		if err != nil {
			return "", err
		}
		return grp.Name, nil
	})
)

type cachedIDLookup struct {
	lookupFunc func(int) (string, error)
	valueCache map[int]string
	errorCache map[int]error
}

func (l *cachedIDLookup) Lookup(id int) (string, error) {
	if val, ok := l.valueCache[id]; ok {
		return val, nil
	}
	if err, ok := l.errorCache[id]; ok {
		return "", err
	}
	val, err := l.lookupFunc(id)
	if err == nil {
		l.valueCache[id] = val
	} else {
		l.errorCache[id] = err
	}
	return val, err
}

func newCachedIDLookup(lookupFunc func(int) (string, error)) cachedIDLookup {
	return cachedIDLookup{
		lookupFunc: lookupFunc,
		valueCache: make(map[int]string),
		errorCache: make(map[int]error),
	}
}

// resolvePathInChroot canonicalizes path and chrootPath and verifies that path
// stays within chrootPath. When followFinal is false, only ancestor directories
// of path are resolved so callers using os.Lstat still inspect a final symlink
// itself rather than its target. Paths resolving outside chrootPath return an
// error wrapping os.ErrNotExist so the scanner treats them as absent instead of
// aborting the scan.
func resolvePathInChroot(path string, chrootPath string, followFinal bool) (string, error) {
	if chrootPath == "" {
		return path, nil
	}
	absChroot, err := filepath.Abs(chrootPath)
	if err != nil {
		return "", err
	}
	resolvedChroot, err := filepath.EvalSymlinks(absChroot)
	if err != nil {
		return "", err
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if absPath == absChroot {
		return resolvedChroot, nil
	}
	var resolvedPath string
	if followFinal {
		resolvedPath, err = filepath.EvalSymlinks(absPath)
		if err != nil {
			return "", err
		}
	} else {
		resolvedDir, err := filepath.EvalSymlinks(filepath.Dir(absPath))
		if err != nil {
			return "", err
		}
		resolvedPath = filepath.Join(resolvedDir, filepath.Base(absPath))
	}
	// Per https://stackoverflow.com/questions/28024731/check-if-given-path-is-a-subdirectory-of-another-in-golang
	// filepath.Rel works for out-of-root checks on Linux and Localtoast doesn't support Windows at the moment.
	rel, err := filepath.Rel(resolvedChroot, resolvedPath)
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || rel == ".." {
		return "", fmt.Errorf("path %s resolves to %s which is outside of chroot %s: %w", path, resolvedPath, chrootPath, os.ErrNotExist)
	}
	return resolvedPath, nil
}

// OpenFile opens the specified file for reading. If chrootPath is non-empty,
// it rejects paths resolving outside of chrootPath with an error wrapping os.ErrNotExist.
func OpenFile(ctx context.Context, path string, chrootPath string) (io.ReadCloser, error) {
	resolvedPath, err := resolvePathInChroot(path, chrootPath, true)
	if err != nil {
		return nil, err
	}
	return os.Open(resolvedPath)
}

// FilePermissions returns unix permission-related data for the specified file or directory.
// If chrootPath is non-empty, it rejects paths whose location (including ancestor
// directories) resolves outside of chrootPath with an error wrapping os.ErrNotExist.
func FilePermissions(ctx context.Context, path string, chrootPath string) (*apb.PosixPermissions, error) {
	resolvedPath, err := resolvePathInChroot(path, chrootPath, false)
	if err != nil {
		return nil, err
	}
	fi, err := os.Lstat(resolvedPath)
	if err != nil {
		return nil, err
	}
	sys := fi.Sys()
	uid := int(sys.(*syscall.Stat_t).Uid)
	gid := int(sys.(*syscall.Stat_t).Gid)

	username, err := userIDLookup.Lookup(uid)
	if err != nil {
		// "unknown userid" means the file is unowned (uid not found
		// in /etc/group, possibly because the user got deleted). Leave
		// the username empty to signal this.
		if !strings.Contains(err.Error(), "unknown userid") {
			return nil, err
		}
	}

	groupname, err := groupIDLookup.Lookup(gid)
	if err != nil {
		// "unknown groupid" means the file is ungrouped (gid not found
		// in /etc/group, possibly because the group got deleted). Leave
		// the groupname empty to signal this.
		if !strings.Contains(err.Error(), "unknown groupid") {
			return nil, err
		}
	}

	perms := int32(fi.Mode().Perm())
	// Mode().Perm() only contains the regular permission bits, so add the
	// special flag bits separately.
	if fi.Mode()&fs.ModeSetuid != 0 {
		perms |= SetuidFlag
	}
	if fi.Mode()&fs.ModeSetgid != 0 {
		perms |= SetgidFlag
	}
	if fi.Mode()&fs.ModeSticky != 0 {
		perms |= StickyFlag
	}
	return &apb.PosixPermissions{
		PermissionNum: perms,
		Uid:           int32(uid),
		User:          username,
		Gid:           int32(gid),
		Group:         groupname,
	}, nil
}

// OpenDir opens the specified directory to list its content. If chrootPath is non-empty,
// it rejects paths resolving outside of chrootPath with an error wrapping os.ErrNotExist.
func OpenDir(ctx context.Context, dirPath string, chrootPath string) (scanapi.DirReader, error) {
	resolvedPath, err := resolvePathInChroot(dirPath, chrootPath, true)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(resolvedPath)
	if err != nil {
		return nil, err
	}
	return &localDirReader{file: f, currErr: scanapi.ErrEntryBeforeNext}, nil
}

type localDirReader struct {
	file      *os.File
	currEntry *apb.DirContent
	currErr   error
}

func (d *localDirReader) nextEntry() (*apb.DirContent, error) {
	// Read the next entry until the EOF is reached, there was an error,
	// or a valid entry is found (either a dir, a regular file or a symlink).
	for {
		entries, err := d.file.ReadDir(1)
		if err != nil {
			return nil, err
		}
		e := entries[0]
		if e.IsDir() || e.Type().IsRegular() || e.Type()&fs.ModeSymlink == fs.ModeSymlink {
			return &apb.DirContent{
				Name:      e.Name(),
				IsDir:     e.IsDir(),
				IsSymlink: e.Type()&fs.ModeSymlink == fs.ModeSymlink,
			}, nil
		}
	}
}

func (d *localDirReader) Next() bool {
	d.currEntry, d.currErr = d.nextEntry()
	return d.currErr != io.EOF
}

func (d *localDirReader) Entry() (*apb.DirContent, error) {
	return d.currEntry, d.currErr
}

func (d *localDirReader) Close() error {
	return d.file.Close()
}
