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
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"go.ate.dev/substrate/cmd/ateworker-microvm/internal/ch"
	"go.ate.dev/substrate/cmd/ateworker-microvm/internal/kata"
	"go.ate.dev/substrate/internal/ocispec"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
)

// hasCsiVolumes reports whether any container mounts a CSI volume.
func hasCsiVolumes(containers []*ateworkerpb.Container) bool {
	for _, c := range containers {
		if len(c.GetExternalVolumeMounts()) > 0 {
			return true
		}
	}
	return false
}

// hasFilesystemCsiVolumes reports whether any container mounts a CSI volume
// that reaches the guest over the virtio-fs share.
func hasFilesystemCsiVolumes(containers []*ateworkerpb.Container) bool {
	for _, c := range containers {
		for _, m := range c.GetExternalVolumeMounts() {
			if !m.GetBlock() {
				return true
			}
		}
	}
	return false
}

// blockVolumeNames lists the CSI volumes the containers mount as block
// devices, each once, in the order they first appear. That order is the
// order of their disks in the VM config.
func blockVolumeNames(containers []*ateworkerpb.Container) []string {
	var names []string
	seen := map[string]bool{}
	for _, c := range containers {
		for _, m := range c.GetExternalVolumeMounts() {
			if m.GetBlock() && !seen[m.GetName()] {
				seen[m.GetName()] = true
				names = append(names, m.GetName())
			}
		}
	}
	return names
}

// blockVolumeDisks appends a virtio-blk disk for each block CSI volume to
// disks, after the upper disks, and returns the guest mount of each in disk
// order. atelet published each volume's device at extDir/<name>.
func blockVolumeDisks(disks []ch.DiskConfig, extDir string, containers []*ateworkerpb.Container) ([]ch.DiskConfig, []kata.UpperDisk, error) {
	var mounts []kata.UpperDisk
	for _, name := range blockVolumeNames(containers) {
		dev := filepath.Join(extDir, name)
		fi, err := os.Stat(dev)
		if err != nil {
			return nil, nil, fmt.Errorf("while checking block volume %q: %w", name, err)
		}
		if fi.Mode()&os.ModeDevice == 0 || fi.Mode()&os.ModeCharDevice != 0 {
			return nil, nil, fmt.Errorf("block volume %q at %q is not a block device", name, dev)
		}
		m, err := kata.BlockVolumeMount(len(disks), name)
		if err != nil {
			return nil, nil, err
		}
		// Direct for the reason upperDisks gives: the guest caches the volume,
		// so a host copy would only count against the actor's memory.high.
		disks = append(disks, ch.DiskConfig{Path: dev, Direct: true, ImageType: "Raw", NumQueues: 1, QueueSize: 256, PciSegment: 1})
		mounts = append(mounts, m)
	}
	return disks, mounts, nil
}

// memorySnapshotHasBlockVolumes reports whether the VM config of the MEMORY
// snapshot in restoreDir has a disk for every block volume in names. One
// without, such as a golden booted before the volume existed, cannot resume
// with the volume attached.
func memorySnapshotHasBlockVolumes(restoreDir string, names []string) (bool, error) {
	if len(names) == 0 {
		return true, nil
	}
	b, err := os.ReadFile(filepath.Join(restoreDir, "config.json"))
	if err != nil {
		return false, err
	}
	var cfg struct {
		Disks []struct {
			Path string `json:"path"`
		} `json:"disks"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return false, fmt.Errorf("parsing the snapshot config in %q: %w", restoreDir, err)
	}
	disks := map[string]bool{}
	for _, d := range cfg.Disks {
		disks[filepath.Base(d.Path)] = true
	}
	for _, name := range names {
		if !disks[name] {
			return false, nil
		}
	}
	return true, nil
}

// stageCsiVolumes bind-mounts src, the actor's host CSI volumes directory,
// into the sandbox's shared virtio-fs tree at SharedDir(actorUID)/csi.
func (s *AteWorkerService) stageCsiVolumes(ctx context.Context, actorUID, src string) error {
	if _, err := os.Stat(src); err != nil {
		return fmt.Errorf("while checking CSI volumes dir %q: %w", src, err)
	}
	if err := kata.BindIntoShare(ctx, src, actorUID, ocispec.ShareCSI); err != nil {
		return fmt.Errorf("while binding CSI volumes into the shared tree: %w", err)
	}
	return nil
}
