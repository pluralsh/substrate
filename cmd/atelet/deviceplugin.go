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
	"errors"
	"log/slog"
	"os"
	"time"

	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"

	"go.ate.dev/substrate/internal/deviceplugin"
)

// hostDevRoot is where the node's /dev is mounted into atelet (see
// manifests/ate-install/atelet.yaml), read only to detect which device nodes
// exist; workers are handed the real host paths, which kubelet resolves.
const hostDevRoot = "/host/dev"

// startDevicePlugins advertises the sandbox host devices present on this node to
// kubelet as extended resources, in the background for the lifetime of ctx. This
// is what lets a worker be granted /dev/kvm without running privileged. atelet
// already runs per node, so it hosts this rather than adding a second DaemonSet.
// It also advertises the node's block volume slots once they exist.
//
// Failures are logged, never fatal: a node that cannot advertise devices still
// runs every sandbox class that needs none.
func startDevicePlugins(ctx context.Context) {
	// Without the kubelet plugin directory there is nobody to register with, and
	// atelet runs in environments that do not mount it (tests, minimal installs).
	if _, err := os.Stat(pluginapi.DevicePluginPath); err != nil {
		slog.InfoContext(ctx, "Kubelet device plugin directory unavailable; not advertising host devices",
			slog.String("path", pluginapi.DevicePluginPath), slog.Any("err", err))
		return
	}

	go runPlugin(ctx, deviceplugin.ResourceBlockVolumeSlots, func() (*deviceplugin.Plugin, bool) {
		return deviceplugin.NewBlockVolumeSlots(sysBlock), waitForBlockVolumeSlots(ctx)
	})

	devices := deviceplugin.Available(deviceplugin.SandboxDevices, hostDevRoot)
	if len(devices) == 0 {
		slog.InfoContext(ctx, "No sandbox host devices present on this node; not advertising any",
			slog.String("devRoot", hostDevRoot))
		return
	}

	for _, dev := range devices {
		go runPlugin(ctx, dev.ResourceName, func() (*deviceplugin.Plugin, bool) { return deviceplugin.New(dev), true })
	}
}

func runPlugin(ctx context.Context, resource string, build func() (*deviceplugin.Plugin, bool)) {
	p, ok := build()
	if !ok {
		return
	}
	if err := p.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		slog.ErrorContext(ctx, "Device plugin stopped",
			slog.String("resource", resource), slog.Any("err", err))
	}
}

// sysBlock lists the node's block devices. sysfs isn't namespaced by the
// container runtime, so atelet's own /sys/block is the node's.
const sysBlock = "/sys/block"

// blockVolumeSlotPoll is how often atelet looks for block volume slots on a
// node that has none yet.
const blockVolumeSlotPoll = 15 * time.Second

// waitForBlockVolumeSlots waits until the node has block volume slots, which
// node setup may create after atelet starts, and reports whether it found any
// before ctx ended. Most nodes never get any.
func waitForBlockVolumeSlots(ctx context.Context) bool {
	ticker := time.NewTicker(blockVolumeSlotPoll)
	defer ticker.Stop()
	for {
		paths, err := deviceplugin.BlockVolumeSlots(sysBlock)
		if err != nil {
			slog.ErrorContext(ctx, "Listing block volume slots failed", slog.Any("err", err))
		}
		if len(paths) > 0 {
			slog.InfoContext(ctx, "Found block volume slots", slog.Int("count", len(paths)))
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}
