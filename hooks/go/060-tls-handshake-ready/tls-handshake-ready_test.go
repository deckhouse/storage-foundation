/*
Copyright 2026 Flant JSC

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package hooks_common

import "testing"

func TestEvaluateOwnership(t *testing.T) {
	other := caState{Ready: true}
	csi := func(uid string) caState { return caState{Ready: true, ManagedBy: ownerCSINFS, HandoverUID: uid} }
	for name, tc := range map[string]struct {
		cas      []caState
		module   string
		handover *handoverState
		want     ownershipState
	}{
		"other source without csi-nfs":           {[]caState{other}, "", nil, ownershipState{true, true}},
		"disabled csi source is ignored":         {[]caState{csi("old")}, moduleDisabled, nil, ownershipState{false, true}},
		"unknown module state fails closed":      {[]caState{other}, "Unknown", nil, ownershipState{}},
		"enabled without marker fails closed":    {[]caState{other}, moduleEnabled, nil, ownershipState{}},
		"unknown protocol fails closed":          {[]caState{other}, moduleEnabled, &handoverState{ProtocolVersion: "2", DesiredOwner: ownerFoundation}, ownershipState{}},
		"unknown owner fails closed":             {[]caState{other}, moduleEnabled, &handoverState{ProtocolVersion: "1", DesiredOwner: "other"}, ownershipState{}},
		"csi owner keeps foundation passive":     {[]caState{csi("current")}, moduleEnabled, &handoverState{UID: "current", ProtocolVersion: "1", DesiredOwner: ownerCSINFS}, ownershipState{true, false}},
		"foundation owns current csi source":     {[]caState{csi("current")}, moduleEnabled, &handoverState{UID: "current", ProtocolVersion: "1", DesiredOwner: ownerFoundation}, ownershipState{true, true}},
		"stale handover uid excludes csi source": {[]caState{csi("old")}, moduleEnabled, &handoverState{UID: "current", ProtocolVersion: "1", DesiredOwner: ownerFoundation}, ownershipState{false, true}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := evaluateOwnership(tc.cas, tc.module, tc.handover); got != tc.want {
				t.Fatalf("evaluateOwnership() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestPointer(t *testing.T) {
	if v := pointer(true); v == nil || !*v {
		t.Fatal("pointer must preserve the value")
	}
}
