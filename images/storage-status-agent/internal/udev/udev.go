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

package udev

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/pilebones/go-udev/crawler"

	"github.com/deckhouse/sds-common-lib/fs"
)

var ErrInvalidDeviceNameFormat = errors.New("invalid device name format")

// ErrSequenceNumberNotFound is returned when the SEQNUM property is not found
var ErrSequenceNumberNotFound = errors.New("sequence number not found")

// DeviceID represents a device identifier using major and minor numbers
type DeviceID struct {
	Major int // Major device number
	Minor int // Minor device number
}

// String returns the device ID as a string in "major:minor" format.
// This is the standard representation for device identifiers in Linux.
func (d DeviceID) String() string {
	return fmt.Sprintf("%d:%d", d.Major, d.Minor)
}

func (d DeviceID) MarshalJSON() ([]byte, error) {
	return json.Marshal(d.String())
}

// UdevData contains parsed udev data for a device
type UdevData struct {
	DeviceID   DeviceID          `json:"deviceID"`   // Device identifier (MAJOR:MINOR)
	Properties map[string]string `json:"properties"` // Parsed properties (E: lines)
	Devlinks   []string          `json:"devlinks"`   // Parsed devlinks (S: lines)
}

func NewUdevDataByUdevEnv(env map[string]string) (UdevData, error) {
	properties := maps.Clone(env)
	var links []string

	// Extract devlinks from DEVLINKS if available
	if devLinks, exists := env["DEVLINKS"]; exists && devLinks != "" {
		links = strings.Fields(devLinks)
		delete(env, "DEVLINKS")
	}

	// Extract device ID from properties
	deviceID, err := GetDeviceID(properties)
	if err != nil {
		return UdevData{}, fmt.Errorf("failed to extract device ID from udev device: %w", err)
	}

	return UdevData{
		DeviceID:   deviceID,
		Properties: properties,
		Devlinks:   links,
	}, nil
}

// ParseUdevDataInline parses raw udev data content into structured format.
// It processes udev data lines (E: for properties, S: for devlinks) and extracts device ID from the device name.
// Returns structured UdevData and an error if parsing fails.
func ParseUdevDataInline(env map[string]string, content string) (UdevData, error) {
	properties := env
	var devlinks []string

	for line := range strings.SplitSeq(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		// Parse properties (E: lines)
		if after, ok := strings.CutPrefix(line, "E:"); ok {
			prop := after
			if idx := strings.Index(prop, "="); idx != -1 {
				key := prop[:idx]
				value := prop[idx+1:]
				properties[key] = value
			}
		}

		// Parse devlinks (S: lines)
		if after, ok := strings.CutPrefix(line, "S:"); ok {
			symlink := after
			if !strings.HasPrefix(symlink, "/dev/") {
				symlink = "/dev/" + symlink
			}
			devlinks = append(devlinks, symlink)
		}

		// Parse initialized (I: lines)
		if after, ok := strings.CutPrefix(line, "I:"); ok {
			properties["USEC_INITIALIZED"] = after
		}
	}

	udevData, err := NewUdevDataByUdevEnv(properties)
	if err != nil {
		return udevData, err
	}

	udevData.Devlinks = append(udevData.Devlinks, devlinks...)

	return udevData, nil
}

// unifyUdevEnv updates the DEVNAME value to start with /dev/ as they arrived by udev event
func unifyUdevEnv(env map[string]string) map[string]string {
	if env == nil {
		return env
	}

	if devName, found := env["DEVNAME"]; found {
		if !strings.HasPrefix(devName, "/dev/") {
			env["DEVNAME"] = "/dev/" + devName
		}
	}

	if env["SUBSYSTEM"] == "block" {
		if devpath, has := env["DEVPATH"]; has && devpath[0] != '/' {
			env["DEVPATH"] = "/devices/virtual/block/" + devpath
		}
	}

	return env
}

// readSysfsFile reads content from a sysfs file
func readSysfsFile(fileSystem fs.OS, path string) (string, error) {
	file, err := fileSystem.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()

	content, err := io.ReadAll(file)
	if err != nil {
		return "", err
	}

	return string(content), nil
}

func NewUdevDataFromCrawlerDevice(fileSystem fs.OS, device *crawler.Device) (udevData UdevData, err error) {
	// make them the same as we have in udev
	device.Env = unifyUdevEnv(device.Env)

	if device.KObj != "" {
		device.Env["DEVPATH"] = device.KObj
	}

	if device.Env["SUBSYSTEM"] == "block" {
		content, err := readSysfsFile(
			fileSystem,
			fmt.Sprintf("/run/udev/data/b%s:%s", device.Env["MAJOR"], device.Env["MINOR"]),
		)
		if err == nil {
			return ParseUdevDataInline(device.Env, content)
		}
	}

	return NewUdevDataByUdevEnv(device.Env)
}

// GetDeviceID extracts the device ID from udev data properties
// Returns error if MAJOR:MINOR cannot be extracted or parsed
func GetDeviceID(properties map[string]string) (DeviceID, error) {
	majorStr, hasMajor := properties["MAJOR"]
	if !hasMajor {
		return DeviceID{}, fmt.Errorf("MAJOR property not found")
	}

	minorStr, hasMinor := properties["MINOR"]
	if !hasMinor {
		return DeviceID{}, fmt.Errorf("MINOR property not found")
	}

	// Parse major and minor numbers
	var major, minor int
	if _, err := fmt.Sscanf(majorStr, "%d", &major); err != nil {
		return DeviceID{}, fmt.Errorf("failed to parse MAJOR '%s': %w", majorStr, err)
	}

	if _, err := fmt.Sscanf(minorStr, "%d", &minor); err != nil {
		return DeviceID{}, fmt.Errorf("failed to parse MINOR '%s': %w", minorStr, err)
	}

	return DeviceID{Major: major, Minor: minor}, nil
}

// GetSequenceNumber returns the sequence number from the udev data properties.
// Returns the sequence number and an error if not found or parsing failed.
// The sequence number is used to determine the order of udev events.
func (u *UdevData) GetSequenceNumber() (uint64, error) {
	seqStr, exists := u.Properties["SEQNUM"]
	if !exists {
		return 0, ErrSequenceNumberNotFound
	}

	seqNum, err := strconv.ParseUint(seqStr, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("failed to parse SEQNUM '%s': %w", seqStr, err)
	}

	return seqNum, nil
}

// Equals compares two UdevData objects for equality.
// It checks if all fields (DeviceID, Properties, and devlinks) are equal between the two objects.
func (u *UdevData) Equals(other *UdevData) bool {
	if u == nil && other == nil {
		return true
	}
	if u == nil || other == nil {
		return false
	}

	// Compare DeviceID
	if u.DeviceID != other.DeviceID {
		return false
	}

	// Compare Properties maps using maps.Equal
	if !maps.Equal(u.Properties, other.Properties) {
		return false
	}

	// Compare devlinks slices using slices.Equal
	if !slices.Equal(u.Devlinks, other.Devlinks) {
		return false
	}

	return true
}
