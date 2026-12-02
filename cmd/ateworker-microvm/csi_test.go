//go:build linux

// Copyright 2026 The Agent Substrate Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"go.ate.dev/substrate/cmd/ateworker-microvm/internal/ch"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
)

func TestHasCsiVolumes(t *testing.T) {
	tests := []struct {
		name       string
		containers []*ateworkerpb.Container
		want       bool
	}{
		{
			name:       "empty containers",
			containers: nil,
			want:       false,
		},
		{
			name: "no CSI volumes",
			containers: []*ateworkerpb.Container{
				{
					Name: "c1",
					DurableDirVolumeMounts: []*ateworkerpb.VolumeMount{
						{Name: "data", MountPath: "/data"},
					},
				},
			},
			want: false,
		},
		{
			name: "has CSI volumes",
			containers: []*ateworkerpb.Container{
				{
					Name: "c1",
					ExternalVolumeMounts: []*ateworkerpb.VolumeMount{
						{Name: "csi-vol", MountPath: "/csi"},
					},
				},
			},
			want: true,
		},
		{
			name: "multiple containers, one has CSI",
			containers: []*ateworkerpb.Container{
				{
					Name: "c1",
				},
				{
					Name: "c2",
					ExternalVolumeMounts: []*ateworkerpb.VolumeMount{
						{Name: "csi-vol", MountPath: "/csi"},
					},
				},
			},
			want: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasCsiVolumes(tc.containers); got != tc.want {
				t.Errorf("hasCsiVolumes() = %v, want %v", got, tc.want)
			}
		})
	}
}

func blockTestContainers() []*ateworkerpb.Container {
	return []*ateworkerpb.Container{
		{Name: "web", ExternalVolumeMounts: []*ateworkerpb.VolumeMount{
			{Name: "home", MountPath: "/home", Block: true},
			{Name: "cache", MountPath: "/cache"},
		}},
		{Name: "sidecar", ExternalVolumeMounts: []*ateworkerpb.VolumeMount{
			{Name: "home", MountPath: "/home", Block: true},
			{Name: "scratch", MountPath: "/scratch", Block: true},
		}},
	}
}

// Each block volume gets one disk, however many containers mount it, in the
// order the volumes first appear.
func TestBlockVolumeNames(t *testing.T) {
	if got, want := blockVolumeNames(blockTestContainers()), []string{"home", "scratch"}; !slices.Equal(got, want) {
		t.Errorf("blockVolumeNames = %q, want %q", got, want)
	}
	if !hasFilesystemCsiVolumes(blockTestContainers()) {
		t.Error("hasFilesystemCsiVolumes = false with a filesystem volume mounted")
	}
	onlyBlock := []*ateworkerpb.Container{{Name: "web", ExternalVolumeMounts: []*ateworkerpb.VolumeMount{{Name: "home", MountPath: "/home", Block: true}}}}
	if hasFilesystemCsiVolumes(onlyBlock) {
		t.Error("hasFilesystemCsiVolumes = true with only block volumes")
	}
}

// What atelet published must be a block device: a directory or file there
// means the driver mounted a filesystem instead.
func TestBlockVolumeDisksRejectsNonDevices(t *testing.T) {
	extDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(extDir, "home"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(extDir, "scratch"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := blockVolumeDisks([]ch.DiskConfig{{Path: "/upper/web.upper.ext4"}}, extDir, blockTestContainers()); err == nil {
		t.Error("blockVolumeDisks over a regular file = nil error, want one")
	}
	disks, mounts, err := blockVolumeDisks(nil, extDir, nil)
	if err != nil || disks != nil || mounts != nil {
		t.Errorf("blockVolumeDisks with no block volumes = %v, %v, %v", disks, mounts, err)
	}
}

func TestMemorySnapshotHasBlockVolumes(t *testing.T) {
	dir := t.TempDir()
	cfg := `{"disks":[{"path":"/upper/web.upper.ext4"},{"path":"/var/lib/ate/actors/a/volumes/home"}]}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		names []string
		want  bool
	}{
		{nil, true},
		{[]string{"home"}, true},
		{[]string{"home", "scratch"}, false},
	} {
		got, err := memorySnapshotHasBlockVolumes(dir, tc.names)
		if err != nil || got != tc.want {
			t.Errorf("memorySnapshotHasBlockVolumes(%q) = %v, %v; want %v, nil", tc.names, got, err, tc.want)
		}
	}
}

func TestRewriteBlockVolumeDiskPaths(t *testing.T) {
	cfg := map[string]any{"disks": []any{
		map[string]any{"path": "/var/lib/ate/actors/old/rootfs-upper/web" + upperDiskSuffix},
		map[string]any{"path": "/var/lib/ate/actors/old/volumes/home"},
	}}
	changed, err := rewriteUpperDiskPaths(cfg, "config.json", "/var/lib/ate/actors/new/rootfs-upper", "/var/lib/ate/actors/new/volumes", []string{"home"})
	if err != nil || !changed {
		t.Fatalf("rewriteUpperDiskPaths = %v, %v; want true, nil", changed, err)
	}
	got := cfg["disks"].([]any)[1].(map[string]any)["path"]
	if want := "/var/lib/ate/actors/new/volumes/home"; got != want {
		t.Errorf("block volume disk path = %q, want %q", got, want)
	}
	// A volume the spec no longer mounts as a block device is not repointed.
	if _, err := rewriteUpperDiskPaths(cfg, "config.json", "/x", "/y", nil); err == nil {
		t.Error("rewriteUpperDiskPaths of an unknown block volume = nil error, want one")
	}
}
