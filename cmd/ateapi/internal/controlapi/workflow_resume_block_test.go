// Copyright 2026 The Agent Substrate Authors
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

package controlapi

import (
	"context"
	"testing"

	"go.ate.dev/substrate/api/ateapi/v1"
	"go.ate.dev/substrate/cmd/ateapi/internal/store/storetest"
	"go.ate.dev/substrate/internal/preview"
	"go.ate.dev/substrate/internal/proto/ateletpb"
	"go.ate.dev/substrate/internal/resources"
)

// A BLOCK volume lives outside every snapshot, so a MEMORY snapshot restores
// with its memory only while no sandbox has run on the volume since it was
// taken. Each start records that it may have.
func TestEnsureAteletRestored_BlockVolumesGateMemory(t *testing.T) {
	gates := preview.NewForTest(t, string(preview.GateExternalVolumes), string(preview.GatePerTemplateSnapshotLocation))
	tests := []struct {
		name           string
		mode           ateapi.ExternalVolumeMode
		blockUsedAfter int32
		wantFidelity   ateletpb.SnapshotFidelity
		wantBlock      bool
		wantStamp      int32
	}{
		{
			name:         "first resume after a suspend restores memory",
			mode:         ateapi.ExternalVolumeMode_EXTERNAL_VOLUME_MODE_BLOCK,
			wantFidelity: ateletpb.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
			wantBlock:    true,
			wantStamp:    1,
		},
		{
			// A crash revert, or a retry after a restore that resumed the
			// guest, comes back to the same snapshot.
			name:           "a sandbox ran after the snapshot",
			mode:           ateapi.ExternalVolumeMode_EXTERNAL_VOLUME_MODE_BLOCK,
			blockUsedAfter: 1,
			wantFidelity:   ateletpb.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS,
			wantBlock:      true,
			wantStamp:      1,
		},
		{
			name:           "filesystem volumes keep memory",
			mode:           ateapi.ExternalVolumeMode_EXTERNAL_VOLUME_MODE_FILESYSTEM,
			blockUsedAfter: 1,
			wantFidelity:   ateletpb.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
			wantStamp:      1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			persistence := newTestPersistence(t)
			w, atelet := newWireCaptureWorkflow(t, persistence)
			w.gates = gates

			storetest.MustCreateAtespace(t, ctx, persistence, "ns")
			tmpl, err := persistence.CreateActorTemplate(ctx, &ateapi.ActorTemplate{
				Metadata:       &ateapi.ResourceMetadata{Atespace: "ns", Name: "tmpl1"},
				SnapshotConfig: &ateapi.SnapshotConfig{StorageLocation: testStorageLocation},
				Volumes: []*ateapi.Volume{{
					Name: "home",
					External: &ateapi.ExternalVolumeSource{Template: &ateapi.ExternalVolumeTemplate{
						CapacityBytes: 1 << 30, StorageClassName: "sc", VolumeMode: tt.mode,
					}},
				}},
				Containers: []*ateapi.Container{{
					Name: "main", Image: "img",
					VolumeMounts: []*ateapi.VolumeMount{{Name: "home", MountPath: "/home"}},
				}},
			})
			if err != nil {
				t.Fatalf("create template: %v", err)
			}
			actorRef := resources.ActorRef{Atespace: "team-a", Name: "id1"}
			seedWorkflowActor(t, ctx, persistence, actorRef, "ns", "tmpl1", ateapi.ActorState_ACTOR_STATE_SUSPENDED, func(a *ateapi.Actor) {
				a.Status.WorkerAssignment = wireTestAssignment()
				a.Status.AssignedNode = "node-1"
				a.Status.Snapshots = []*ateapi.Snapshot{newPausedSnapshot(t, 1, ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY, tmpl.GetMetadata().GetUid(), "snap-1", "node-1")}
				a.Status.LastAssignedGeneration = 1
				a.Status.ExternalVolumes = &ateapi.ExternalVolumes{
					Volumes:                  []*ateapi.ExternalVolumeStatus{{Name: "home", StorageVolumeId: "vol-1", VolumeType: "mock"}},
					BlockUsedAfterGeneration: tt.blockUsedAfter,
				}
			})

			actor, loadedTmpl, err := w.loadActorForResume(ctx, actorRef)
			if err != nil {
				t.Fatalf("loadActorForResume: %v", err)
			}
			if _, _, _, err := w.ensureAteletRestored(ctx, actorRef, actor, loadedTmpl, nil); err != nil {
				t.Fatalf("ensureAteletRestored: %v", err)
			}

			restore, _ := atelet.requests()
			if restore == nil {
				t.Fatal("atelet received no Restore")
			}
			if got := restore.GetSnapshot().GetFidelity(); got != tt.wantFidelity {
				t.Errorf("Restore fidelity = %v, want %v", got, tt.wantFidelity)
			}
			if got := restore.GetSpec().GetVolumes()[0].GetExternal().GetBlock(); got != tt.wantBlock {
				t.Errorf("Restore volume block = %v, want %v", got, tt.wantBlock)
			}
			stored, err := persistence.GetActor(ctx, actorRef)
			if err != nil {
				t.Fatalf("GetActor: %v", err)
			}
			if got := stored.GetStatus().GetExternalVolumes().GetBlockUsedAfterGeneration(); got != tt.wantStamp {
				t.Errorf("block_used_after_generation = %d, want %d", got, tt.wantStamp)
			}
		})
	}
}
