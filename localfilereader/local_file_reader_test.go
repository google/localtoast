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

package localfilereader_test

import (
	"context"
	"errors"
	"io/ioutil"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"google.golang.org/protobuf/testing/protocmp"
	"github.com/google/localtoast/localfilereader"
	"github.com/google/localtoast/scanapi"
	apb "github.com/google/localtoast/scannerlib/proto/api_go_proto"
)

const (
	fileName        = "file"
	fileContent     = "FILE_CONTENT"
	filePermission  = 0640
	dirName         = "dir"
	fileSymlinkName = "file_symlink"
	dirSymlinkName  = "dir_symlink"
)

// Create some temporary files before running the tests. Returns the test directory path.
func createTestFiles(t *testing.T) string {
	testDirPath := t.TempDir()
	if err := ioutil.WriteFile(filepath.Join(testDirPath, fileName), []byte(fileContent), filePermission); err != nil {
		t.Fatalf("error creating file %s: %v", filepath.Join(testDirPath, fileName), err)
	}
	if err := os.Mkdir(filepath.Join(testDirPath, dirName), filePermission); err != nil {
		t.Fatalf("error creating directory %s: %v", filepath.Join(testDirPath, dirName), err)
	}
	if err := os.Symlink(filepath.Join(testDirPath, fileName), filepath.Join(testDirPath, fileSymlinkName)); err != nil {
		t.Fatalf("error creating symlink %s: %v", filepath.Join(testDirPath, fileSymlinkName), err)
	}
	if err := os.Symlink(filepath.Join(testDirPath, dirName), filepath.Join(testDirPath, dirSymlinkName)); err != nil {
		t.Fatalf("error creating symlink %s: %v", filepath.Join(testDirPath, dirSymlinkName), err)
	}

	return testDirPath
}

func TestOpenFile(t *testing.T) {
	testDirPath := createTestFiles(t)
	testFilePath := filepath.Join(testDirPath, fileName)
	reader, err := localfilereader.OpenFile(context.Background(), testFilePath, "")
	if err != nil {
		t.Fatalf("localfilereader.OpenFile(%s, \"\") had unexpected error: %v", testFilePath, err)
	}
	content, err := ioutil.ReadAll(reader)
	if err != nil {
		t.Fatalf("Reading file %s had unexpected error: %v", testFilePath, err)
	}
	if string(content) != fileContent {
		t.Errorf("Got file content %q, expected %q", content, fileContent)
	}
}

type chrootTestLayout struct {
	baseDir         string
	chrootDir       string
	chrootLink      string
	inFile          string
	inSubdir        string
	inAbsFileLink   string
	inRelFileLink   string
	inDirLink       string
	outFile         string
	outAbsFileLink  string
	outRelFileLink  string
	outDirLink      string
	siblingFileLink string
}

func createChrootTestLayout(t *testing.T) chrootTestLayout {
	t.Helper()
	baseDir := t.TempDir()
	chrootDir := filepath.Join(baseDir, "chroot")
	outsideDir := filepath.Join(baseDir, "outside")
	siblingDir := filepath.Join(baseDir, "chroot_sibling")
	inSubdir := filepath.Join(chrootDir, "subdir")
	for _, d := range []string{chrootDir, outsideDir, siblingDir, inSubdir} {
		if err := os.Mkdir(d, 0750); err != nil {
			t.Fatalf("os.Mkdir(%s): %v", d, err)
		}
	}
	inFile := filepath.Join(chrootDir, fileName)
	outFile := filepath.Join(outsideDir, "secret")
	siblingFile := filepath.Join(siblingDir, "secret")
	if err := os.WriteFile(inFile, []byte(fileContent), filePermission); err != nil {
		t.Fatalf("os.WriteFile(%s): %v", inFile, err)
	}
	if err := os.WriteFile(outFile, []byte("OUTSIDE_CONTENT"), 0600); err != nil {
		t.Fatalf("os.WriteFile(%s): %v", outFile, err)
	}
	if err := os.WriteFile(siblingFile, []byte("SIBLING_CONTENT"), 0600); err != nil {
		t.Fatalf("os.WriteFile(%s): %v", siblingFile, err)
	}
	l := chrootTestLayout{
		baseDir:         baseDir,
		chrootDir:       chrootDir,
		chrootLink:      filepath.Join(baseDir, "chroot_link"),
		inFile:          inFile,
		inSubdir:        inSubdir,
		inAbsFileLink:   filepath.Join(chrootDir, "in_abs_link"),
		inRelFileLink:   filepath.Join(inSubdir, "in_rel_link"),
		inDirLink:       filepath.Join(chrootDir, "in_dir_link"),
		outFile:         outFile,
		outAbsFileLink:  filepath.Join(chrootDir, "out_abs_link"),
		outRelFileLink:  filepath.Join(chrootDir, "out_rel_link"),
		outDirLink:      filepath.Join(chrootDir, "out_dir_link"),
		siblingFileLink: filepath.Join(chrootDir, "sibling_link"),
	}
	links := [][2]string{
		{chrootDir, l.chrootLink},
		{inFile, l.inAbsFileLink},
		{filepath.Join("..", fileName), l.inRelFileLink},
		{inSubdir, l.inDirLink},
		{outFile, l.outAbsFileLink},
		{filepath.Join("..", "outside", "secret"), l.outRelFileLink},
		{outsideDir, l.outDirLink},
		{siblingFile, l.siblingFileLink},
	}
	for _, link := range links {
		if err := os.Symlink(link[0], link[1]); err != nil {
			t.Fatalf("os.Symlink(%s, %s): %v", link[0], link[1], err)
		}
	}
	return l
}

func TestOpenFileSymlinkChroot(t *testing.T) {
	l := createChrootTestLayout(t)
	t.Chdir(l.baseDir)
	testCases := []struct {
		desc        string
		filePath    string
		chrootPath  string
		wantContent string
		wantErr     bool
	}{
		{
			desc:        "absolute symlink inside chroot",
			filePath:    l.inAbsFileLink,
			chrootPath:  l.chrootDir,
			wantContent: fileContent,
		},
		{
			desc:        "relative symlink inside chroot",
			filePath:    l.inRelFileLink,
			chrootPath:  l.chrootDir,
			wantContent: fileContent,
		},
		{
			desc:        "symlinked chroot path",
			filePath:    filepath.Join(l.chrootLink, "in_abs_link"),
			chrootPath:  l.chrootLink,
			wantContent: fileContent,
		},
		{
			desc:        "relative chroot path",
			filePath:    filepath.Join("chroot", "in_abs_link"),
			chrootPath:  "chroot",
			wantContent: fileContent,
		},
		{
			desc:        "empty chroot allows symlink outside dir",
			filePath:    l.outAbsFileLink,
			chrootPath:  "",
			wantContent: "OUTSIDE_CONTENT",
		},
		{
			desc:       "absolute symlink outside chroot",
			filePath:   l.outAbsFileLink,
			chrootPath: l.chrootDir,
			wantErr:    true,
		},
		{
			desc:       "relative symlink outside chroot",
			filePath:   l.outRelFileLink,
			chrootPath: l.chrootDir,
			wantErr:    true,
		},
		{
			desc:       "intermediate directory symlink outside chroot",
			filePath:   filepath.Join(l.outDirLink, "secret"),
			chrootPath: l.chrootDir,
			wantErr:    true,
		},
		{
			desc:       "dot-dot traversal to regular file outside chroot",
			filePath:   filepath.Join(l.chrootDir, "..", "outside", "secret"),
			chrootPath: l.chrootDir,
			wantErr:    true,
		},
		{
			desc:       "symlink to sibling directory sharing chroot prefix",
			filePath:   l.siblingFileLink,
			chrootPath: l.chrootDir,
			wantErr:    true,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			reader, err := localfilereader.OpenFile(context.Background(), tc.filePath, tc.chrootPath)
			if tc.wantErr {
				if err == nil {
					reader.Close()
					t.Fatalf("localfilereader.OpenFile(%s, %s): got nil, want error", tc.filePath, tc.chrootPath)
				}
				if !errors.Is(err, os.ErrNotExist) {
					t.Errorf("localfilereader.OpenFile(%s, %s): got %v, want error wrapping os.ErrNotExist", tc.filePath, tc.chrootPath, err)
				}
				if !strings.Contains(err.Error(), tc.filePath) {
					t.Errorf("localfilereader.OpenFile(%s, %s): error %q does not include original path", tc.filePath, tc.chrootPath, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("localfilereader.OpenFile(%s, %s): %v", tc.filePath, tc.chrootPath, err)
			}
			defer reader.Close()
			content, err := ioutil.ReadAll(reader)
			if err != nil {
				t.Fatalf("ReadAll(%s): %v", tc.filePath, err)
			}
			if string(content) != tc.wantContent {
				t.Errorf("Got file content %q, want %q", content, tc.wantContent)
			}
		})
	}
}

func TestOpenPropagatesError(t *testing.T) {
	testDirPath := createTestFiles(t)
	nonExistentFilePath := filepath.Join(testDirPath, "non-existent-file")
	_, err := localfilereader.OpenFile(context.Background(), nonExistentFilePath, "")
	if err == nil {
		t.Errorf("localfilereader.OpenFile(%s) didn't return an error", nonExistentFilePath)
	}
}

func TestOpenDir(t *testing.T) {
	testDirPath := createTestFiles(t)
	d, err := localfilereader.OpenDir(context.Background(), testDirPath, "")
	if err != nil {
		t.Fatalf("localfilereader.OpenDir(%s) had unexpected error: %v", testDirPath, err)
	}
	files, err := scanapi.DirReaderToSlice(d)
	if err != nil {
		t.Fatalf("scanapi.DirReaderToSlice had unexpected error: %v", err)
	}
	expected := []*apb.DirContent{
		&apb.DirContent{Name: fileName, IsDir: false, IsSymlink: false},
		&apb.DirContent{Name: dirName, IsDir: true, IsSymlink: false},
		&apb.DirContent{Name: fileSymlinkName, IsDir: false, IsSymlink: true},
		&apb.DirContent{Name: dirSymlinkName, IsDir: false, IsSymlink: true},
	}
	sortProtosOpt := cmpopts.SortSlices(func(c1, c2 *apb.DirContent) bool {
		return c1.String() < c2.String()
	})
	if diff := cmp.Diff(expected, files, protocmp.Transform(), sortProtosOpt); diff != "" {
		t.Errorf("localfilereader.OpenDir(%s) returned unexpected diff (-want +got):\n%s", testDirPath, diff)
	}
}

func TestOpenDirPropagatesError(t *testing.T) {
	testDirPath := createTestFiles(t)
	nonExistentDirPath := filepath.Join(testDirPath, "non-existent-dir")
	d, err := localfilereader.OpenDir(context.Background(), nonExistentDirPath, "")
	if err == nil {
		d.Close()
		t.Errorf("localfilereader.OpenDir(%s) err got: %v, want: error", nonExistentDirPath, err)
	}
}

func TestOpenDirErrNextAfterRemove(t *testing.T) {
	testDirPath := createTestFiles(t)
	dirPath := filepath.Join(testDirPath, dirName)
	d, err := localfilereader.OpenDir(context.Background(), dirPath, "")
	if err != nil {
		t.Fatalf("localfilereader.OpenDir(%s) had unexpected error: %v", dirPath, err)
	}
	defer d.Close()
	if err = os.Remove(dirPath); err != nil {
		t.Fatalf("os.Remove(%s) had unexpected error: %v", dirPath, err)
	}

	if got := d.Next(); !got {
		t.Fatalf("DirReader.Next() got: %v, want: true", got)
	}
	if _, err := d.Entry(); err == nil {
		t.Errorf("DirReader.Entry() err got: %v, want: error", err)
	}
}

func TestOpenDirErrEntryBeforeNext(t *testing.T) {
	testDirPath := createTestFiles(t)
	dirPath := filepath.Join(testDirPath, dirName)
	d, err := localfilereader.OpenDir(context.Background(), dirPath, "")
	if err != nil {
		t.Fatalf("localfilereader.OpenDir(%s) had unexpected error: %v", dirPath, err)
	}
	defer d.Close()
	if _, err := d.Entry(); err == nil {
		t.Errorf("DirReader.Entry() err got: %v, want: error", err)
	}
}

func TestOpenDirErrAfterClose(t *testing.T) {
	testDirPath := createTestFiles(t)
	dirPath := filepath.Join(testDirPath, dirName)
	d, err := localfilereader.OpenDir(context.Background(), dirPath, "")
	if err != nil {
		t.Fatalf("localfilereader.OpenDir(%s) had unexpected error: %v", dirPath, err)
	}
	d.Close()
	if got := d.Next(); !got {
		t.Fatalf("DirReader.Next() got: %v, want: true", got)
	}
	if _, err := d.Entry(); err == nil {
		t.Errorf("DirReader.Entry() err got: %v, want: error", err)
	}
}

func TestOpenDirChroot(t *testing.T) {
	l := createChrootTestLayout(t)
	testCases := []struct {
		desc       string
		dirPath    string
		chrootPath string
		wantErr    bool
	}{
		{
			desc:       "chroot root",
			dirPath:    l.chrootDir,
			chrootPath: l.chrootDir,
		},
		{
			desc:       "directory inside chroot",
			dirPath:    l.inSubdir,
			chrootPath: l.chrootDir,
		},
		{
			desc:       "directory symlink inside chroot",
			dirPath:    l.inDirLink,
			chrootPath: l.chrootDir,
		},
		{
			desc:       "directory symlink outside chroot",
			dirPath:    l.outDirLink,
			chrootPath: l.chrootDir,
			wantErr:    true,
		},
		{
			desc:       "dot-dot traversal outside chroot",
			dirPath:    filepath.Join(l.chrootDir, "..", "outside"),
			chrootPath: l.chrootDir,
			wantErr:    true,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			d, err := localfilereader.OpenDir(context.Background(), tc.dirPath, tc.chrootPath)
			if tc.wantErr {
				if err == nil {
					d.Close()
					t.Fatalf("localfilereader.OpenDir(%s, %s): got nil, want error", tc.dirPath, tc.chrootPath)
				}
				if !errors.Is(err, os.ErrNotExist) {
					t.Errorf("localfilereader.OpenDir(%s, %s): got %v, want error wrapping os.ErrNotExist", tc.dirPath, tc.chrootPath, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("localfilereader.OpenDir(%s, %s): %v", tc.dirPath, tc.chrootPath, err)
			}
			d.Close()
		})
	}
}

func TestFilePermissionsChroot(t *testing.T) {
	l := createChrootTestLayout(t)
	linkInfo, err := os.Lstat(l.inAbsFileLink)
	if err != nil {
		t.Fatalf("os.Lstat(%s): %v", l.inAbsFileLink, err)
	}
	wantLinkPerm := int32(linkInfo.Mode().Perm())
	testCases := []struct {
		desc       string
		filePath   string
		chrootPath string
		wantPerm   int32
		wantErr    bool
	}{
		{
			desc:       "file inside chroot",
			filePath:   l.inFile,
			chrootPath: l.chrootDir,
			wantPerm:   filePermission,
		},
		{
			desc:       "chroot root",
			filePath:   l.chrootDir,
			chrootPath: l.chrootDir,
		},
		{
			desc:       "symlinked chroot root",
			filePath:   l.chrootLink,
			chrootPath: l.chrootLink,
		},
		{
			desc:       "symlink inside chroot reports symlink mode",
			filePath:   l.inAbsFileLink,
			chrootPath: l.chrootDir,
			wantPerm:   wantLinkPerm,
		},
		{
			desc:       "symlink pointing outside chroot does not follow target",
			filePath:   l.outAbsFileLink,
			chrootPath: l.chrootDir,
			wantPerm:   wantLinkPerm,
		},
		{
			desc:       "intermediate directory symlink outside chroot",
			filePath:   filepath.Join(l.outDirLink, "secret"),
			chrootPath: l.chrootDir,
			wantErr:    true,
		},
		{
			desc:       "dot-dot traversal outside chroot",
			filePath:   filepath.Join(l.chrootDir, "..", "outside", "secret"),
			chrootPath: l.chrootDir,
			wantErr:    true,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			perm, err := localfilereader.FilePermissions(context.Background(), tc.filePath, tc.chrootPath)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("localfilereader.FilePermissions(%s, %s): got %v, want error", tc.filePath, tc.chrootPath, perm)
				}
				if !errors.Is(err, os.ErrNotExist) {
					t.Errorf("localfilereader.FilePermissions(%s, %s): got %v, want error wrapping os.ErrNotExist", tc.filePath, tc.chrootPath, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("localfilereader.FilePermissions(%s, %s): %v", tc.filePath, tc.chrootPath, err)
			}
			if tc.wantPerm != 0 && perm.GetPermissionNum() != tc.wantPerm {
				t.Errorf("localfilereader.FilePermissions(%s, %s) returned %o, want %o",
					tc.filePath, tc.chrootPath, perm.GetPermissionNum(), tc.wantPerm)
			}
		})
	}
}

func TestFilePermissionsCorrectPermissionNumbers(t *testing.T) {
	testDirPath := createTestFiles(t)
	testFilePath := filepath.Join(testDirPath, fileName)
	permission, err := localfilereader.FilePermissions(context.Background(), testFilePath, "")
	if err != nil {
		t.Fatalf("localfilereader.FilePermissions(%s) had unexpected error: %v", testFilePath, err)
	}
	if permission.GetPermissionNum() != filePermission {
		t.Fatalf("localfilereader.FilePermissions(%s) returned %o, expected %o",
			testFilePath, permission.GetPermissionNum(), filePermission)
	}
}

func TestFilePermissionsCorrectSpecialFlags(t *testing.T) {
	testDirPath := createTestFiles(t)
	testFilePath := filepath.Join(testDirPath, fileName)
	testCases := []struct {
		desc            string
		flagToAdd       os.FileMode
		expectedSetFlag int32
	}{
		{desc: "setuid", flagToAdd: os.ModeSetuid, expectedSetFlag: localfilereader.SetuidFlag},
		{desc: "setgid", flagToAdd: os.ModeSetgid, expectedSetFlag: localfilereader.SetgidFlag},
		{desc: "sticky", flagToAdd: os.ModeSticky, expectedSetFlag: localfilereader.StickyFlag},
	}
	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			os.Chmod(testFilePath, os.FileMode(filePermission)|tc.flagToAdd)
			permission, err := localfilereader.FilePermissions(context.Background(), testFilePath, "")
			if err != nil {
				t.Fatalf("localfilereader.FilePermissions(%s) had unexpected error: %v", testFilePath, err)
			}
			if permission.GetPermissionNum()&tc.expectedSetFlag == 0 {
				t.Fatalf("localfilereader.FilePermissions(%s) returned %o, expected %o flag to be set",
					testFilePath, permission.GetPermissionNum(), tc.expectedSetFlag)
			}
		})
	}
}

func TestFilePermissionsPropagatesError(t *testing.T) {
	testDirPath := createTestFiles(t)
	nonExistentFilePath := filepath.Join(testDirPath, "non-existent-file")
	_, err := localfilereader.FilePermissions(context.Background(), nonExistentFilePath, "")
	if err == nil {
		t.Errorf("localfilereader.FilePermissions(%s) didn't return an error", nonExistentFilePath)
	}
}

func TestFileOwnerCurrentUser(t *testing.T) {
	testDirPath := createTestFiles(t)
	testFilePath := filepath.Join(testDirPath, fileName)
	perm, err := localfilereader.FilePermissions(context.Background(), testFilePath, "")
	if err != nil {
		t.Fatalf("localfilereader.FilePermissions(%s) had unexpected error: %v", testFilePath, err)
	}
	currUser, err := user.Current()
	if err != nil {
		t.Fatalf("user.Current() had unexpected error: %v", err)
	}
	if strconv.Itoa(int(perm.Uid)) != currUser.Uid {
		t.Fatalf("localfilereader.FilePermissions(%s) returned Uid %v, expected %v",
			testFilePath, perm.Uid, currUser.Uid)
	}
	if perm.User != currUser.Username {
		t.Fatalf("localfilereader.FilePermissions(%s) returned User %v, expected %v",
			testFilePath, perm.User, currUser.Username)
	}
}

func TestFilePermissionsDontChange(t *testing.T) {
	testDirPath := createTestFiles(t)
	testFilePath := filepath.Join(testDirPath, fileName)
	perm1, err := localfilereader.FilePermissions(context.Background(), testFilePath, "")
	if err != nil {
		t.Fatalf("localfilereader.FilePermissions(%s) had unexpected error: %v", testFilePath, err)
	}
	perm2, err := localfilereader.FilePermissions(context.Background(), testFilePath, "")
	if err != nil {
		t.Fatalf("localfilereader.FilePermissions(%s) had unexpected error: %v", testFilePath, err)
	}
	if diff := cmp.Diff(perm1, perm2, protocmp.Transform()); diff != "" {
		t.Fatalf("Second call to localfilereader.FilePermissions(%s) returned %v, expected %v",
			testFilePath, perm2, perm1)
	}
}
