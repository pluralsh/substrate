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

package ocispec

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/opencontainers/runtime-spec/specs-go"
	"go.ate.dev/substrate/internal/proto/ateworkerpb"
	"go.ate.dev/substrate/internal/sizing"
)

// SandboxID is the runsc ID of the sandbox. runsc creates it with
// -no-root-container, so it has no process and no rootfs. The underscore
// keeps it outside the k8s-short-name an ActorTemplate container
// name is drawn from, so no actor container can collide with it.
const SandboxID = "_sandbox"

// GVisorOptions describes the gVisor-specific context of one actor container.
type GVisorOptions struct {
	ActorUID      string
	ActorDirs     *ateworkerpb.ActorDirs
	ContainerName string
	// DurableVolumes are declared on the sandbox spec only.
	DurableVolumes []string
	// Size sizes the container's cgroup leaf and caps its /tmp. Only gVisor
	// applies it; a microVM container's limits come from its own declared
	// resources (see sizing).
	Size sizing.SandboxSize
	// Privileged gives the container a read-write /sys and a read-write
	// cgroup hierarchy, so it can run a container engine. The Sentry grants
	// the full capability set (atelet sets it with Privileged) inside the
	// sandbox only. The caller must check that the worker allows privileged
	// actors and run runsc with RunscPrivilegedFlags.
	Privileged bool
}

// RunscPrivilegedFlags are the runsc flags a sandbox with a privileged
// container needs: a container engine's networking uses raw sockets, and
// dockerd v28 and later writes ARP and NA packets on AF_PACKET sockets when it
// brings up an interface.
// https://gvisor.dev/docs/tutorials/docker-in-gvisor/
var RunscPrivilegedFlags = []string{"--net-raw", "--allow-packet-socket-write"}

// GVisorCgroupLeaf names an actor container's cgroup relative to the pod scope.
func GVisorCgroupLeaf(actorUID, containerName string) string {
	return actorUID + "-" + containerName
}

// ShapeGVisor adds runsc CRI annotations, durable-dir mount hints, and
// per-container cgroups to the spec, caps /tmp at half the memory limit, and
// drops mounts and mount options runsc supplies or ignores. A privileged
// container also gets a read-write /sys and cgroup hierarchy. It is
// idempotent.
func ShapeGVisor(spec *specs.Spec, o GVisorOptions) {
	if spec.Annotations == nil {
		spec.Annotations = make(map[string]string)
	}
	spec.Annotations["io.kubernetes.cri.container-name"] = o.ContainerName
	if o.ContainerName == SandboxID {
		spec.Annotations["io.kubernetes.cri.container-type"] = "sandbox"
		for _, v := range o.DurableVolumes {
			spec.Annotations["dev.gvisor.spec.mount."+v+".type"] = "tmpfs"
			spec.Annotations["dev.gvisor.spec.mount."+v+".share"] = "container"
			spec.Annotations["dev.gvisor.spec.mount."+v+".source"] = filepath.Join(o.ActorDirs.GetDurableDirVolumeMountsDir(), v)
			// A tmpfs root is 01777 by default. Make it 0777, as Kubernetes
			// creates an emptyDir.
			spec.Annotations["dev.gvisor.spec.mount."+v+".options"] = "mode=0777"
		}
	} else {
		spec.Annotations["io.kubernetes.cri.container-type"] = "container"
		spec.Annotations["io.kubernetes.cri.sandbox-id"] = SandboxID
	}

	// runsc replaces /dev and /dev/pts with its own mounts and ignores mqueue
	// mounts and the strictatime option, logging a warning for each. It keeps
	// nodev, which it applies to the host bind mount.
	spec.Mounts = slices.DeleteFunc(spec.Mounts, func(m specs.Mount) bool {
		return m.Destination == "/dev" || m.Destination == "/dev/pts" || m.Type == "mqueue"
	})
	for i := range spec.Mounts {
		spec.Mounts[i].Options = slices.DeleteFunc(slices.Clone(spec.Mounts[i].Options), func(opt string) bool {
			return opt == "strictatime"
		})
	}
	// Docker's default cgroup mount, read-write as for a privileged container.
	// runsc serves it from the Sentry's own cgroupfs, never the host's.
	if o.Privileged && !slices.ContainsFunc(spec.Mounts, func(m specs.Mount) bool { return m.Destination == "/sys/fs/cgroup" }) {
		makeSysfsWritable(spec)
		spec.Mounts = append(spec.Mounts, specs.Mount{
			Destination: "/sys/fs/cgroup",
			Type:        "cgroup",
			Source:      "cgroup",
			Options:     []string{"nosuid", "noexec", "nodev", "rw"},
		})
	}
	// runsc's tmpfs defaults to half of the node's memory. Cap /tmp at half the
	// actor's memory limit, matching the guest kernel's default on microVM.
	// runsc requires unchanged mount options across MEMORY restores.
	if mem := o.Size.MemoryBytes; mem > 0 {
		if i := slices.IndexFunc(spec.Mounts, func(m specs.Mount) bool { return m.Destination == "/tmp" && m.Type == "tmpfs" }); i >= 0 {
			opts := slices.DeleteFunc(spec.Mounts[i].Options, func(opt string) bool { return strings.HasPrefix(opt, "size=") })
			spec.Mounts[i].Options = append(opts, fmt.Sprintf("size=%d", max(mem/2, 1)))
		}
	}

	if spec.Linux == nil {
		spec.Linux = &specs.Linux{}
	}
	// Set a colon-free default cgroupsPath relative to the pod scope.
	if spec.Linux.CgroupsPath == "" {
		spec.Linux.CgroupsPath = "/" + GVisorCgroupLeaf(o.ActorUID, o.ContainerName)
	}
	o.Size.ApplyToOCISpec(spec)
}
