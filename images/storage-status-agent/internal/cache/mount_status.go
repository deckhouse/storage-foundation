/*
Copyright 2025 Flant JSC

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

package cache

import "fmt"

// MountStatus represents the status of a mount point with a human-readable reason
type MountStatus struct {
	// OK indicates whether the mount is functioning correctly
	OK bool
	// Reason provides a human-readable explanation of the mount status
	// If OK is true, this should be empty or indicate "Mount is working correctly"
	// If OK is false, this should explain what's wrong with the mount
	Reason string
}

// NewMountStatusOK creates a new MountStatus indicating the mount is working correctly.
// It returns a MountStatus with OK set to true and a default success reason.
func NewMountStatusOK() MountStatus {
	return MountStatus{
		OK:     true,
		Reason: "Mount is working correctly",
	}
}

// NewMountStatusError creates a new MountStatus indicating the mount has an issue.
// It returns a MountStatus with OK set to false and the provided error reason.
func NewMountStatusError(reason string) MountStatus {
	return MountStatus{
		OK:     false,
		Reason: reason,
	}
}

// IsOK returns true if the mount status indicates everything is working.
// It provides a convenient way to check the boolean status without accessing the field directly.
func (ms MountStatus) IsOK() bool {
	return ms.OK
}

// GetReason returns the human-readable reason for the mount status.
// It provides access to the reason string that explains why the mount is or isn't working.
func (ms MountStatus) GetReason() string {
	return ms.Reason
}

// String returns a string representation of the mount status.
// It formats the status as "OK" for working mounts or "Not OK: <reason>" for failed mounts.
func (ms MountStatus) String() string {
	if ms.OK {
		return "OK"
	}
	return fmt.Sprintf("Not OK: %s", ms.Reason)
}
