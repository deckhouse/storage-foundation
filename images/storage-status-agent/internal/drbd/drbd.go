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

package drbd

import (
	"context"
	"fmt"
	"iter"
	"strings"

	"github.com/deckhouse/sds-common-lib/fs"
	"github.com/deckhouse/sds-replicated-volume/images/agent/pkg/drbdutils"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/logger"
)

// Event represents a change event for a DRBD resource
type Event struct {
	ResourceName string
}

//go:generate go tool mockgen -write_source_comment -copyright_file=../../copyright.txt -destination=../mocks/mock_drbd_commander.go -source=drbd.go -package=mocks -imports=drbdutils=github.com/deckhouse/sds-replicated-volume/images/agent/pkg/drbdutils

// DRBDCommander is an interface for executing DRBD commands
type DRBDCommander interface {
	ExecuteStatus(ctx context.Context) (drbdutils.StatusResult, error)
	ExecuteEvents2(ctx context.Context, err *error) iter.Seq[drbdutils.Events2Result]
}

// drbdCommanderImpl implements DRBDCommander using drbdsetup package
type drbdCommanderImpl struct{}

func (d *drbdCommanderImpl) ExecuteStatus(ctx context.Context) (drbdutils.StatusResult, error) {
	return drbdutils.ExecuteStatus(ctx, "")
}

func (d *drbdCommanderImpl) ExecuteEvents2(ctx context.Context, err *error) iter.Seq[drbdutils.Events2Result] {
	return drbdutils.ExecuteEvents2(ctx, err)
}

type Scanner struct {
	Log        logger.Logger
	Events     chan Event
	Available  bool
	Commander  DRBDCommander
	FileSystem fs.OS
}

// CheckDRBDAvailability checks if DRBD kernel module is available and accessible (exported for testing)
func (s *Scanner) CheckDRBDAvailability() error {
	log := s.Log.WithValues("component", "DRBDAvailabilityCheck")

	// First check if /proc/drbd exists (indicates DRBD kernel module is loaded)
	if _, err := s.FileSystem.Stat("/proc/drbd"); err != nil {
		log.Debug("DRBD proc file not found", "error", err)
		return fmt.Errorf("DRBD kernel module not loaded: %w", err)
	}

	log.Info("DRBD kernel module is available and accessible")
	return nil
}

// NewScanner creates a new DRBD scanner instance if DRBD is available.
// It returns the scanner (nil if DRBD not available), the events channel (nil if not available), and whether DRBD is available.
func NewScanner(log logger.Logger, fileSystem fs.OS) (*Scanner, chan Event) {
	// Use the drbdsetup command with full path
	drbdutils.DRBDSetupCommand = "/drbd-utils/sbin/drbdsetup"

	// Check if DRBD is available by checking if /proc/drbd exists
	if _, err := fileSystem.Stat("/proc/drbd"); err != nil {
		log.Info("DRBD kernel module not loaded, DRBD monitoring disabled")
		return nil, nil
	}

	// Log the command path for debugging
	log.Info("DRBD scanner configured",
		"drbdsetup_command", drbdutils.DRBDSetupCommand)
	log.Info("DRBD kernel module detected")

	eventsChan := make(chan Event)
	s := &Scanner{
		Log:        log,
		Events:     eventsChan,
		Available:  true,
		Commander:  &drbdCommanderImpl{},
		FileSystem: fileSystem,
	}
	return s, eventsChan
}

// Start begins the DRBD scanner process.
// It processes DRBD events from the system and sends them to the events channel.
// The scanner runs until the context is cancelled.
func (s *Scanner) Start(ctx context.Context) error {
	log := s.Log.WithValues("component", "DRBDScanner")
	log.Info("starting DRBD scanner")

	// Close the events channel to signal no more events
	defer close(s.Events)

	// Check if DRBD kernel module is available
	if err := s.CheckDRBDAvailability(); err != nil {
		log.Warning("DRBD kernel module not available, DRBD monitoring disabled", "error", err)
		// Return nil to allow the controller to continue without DRBD monitoring
		return nil
	}

	var err error
	eventCount := 0

	log.Info("starting to process DRBD events")
	for ev := range s.processEvents(s.Commander.ExecuteEvents2(ctx, &err)) {
		eventCount++
		log.Debug("added resource update event", "resource", ev, "eventCount", eventCount)

		// Send the event to the channel
		select {
		case s.Events <- Event{ResourceName: string(ev)}:
			log.Trace("sent resource update event", "resource", ev)
		case <-ctx.Done():
			log.Debug("context cancelled, stopping event sending")
			return ctx.Err()
		}
	}

	log.Info("finished processing DRBD events", "totalEvents", eventCount)

	if err != nil {
		log.Error(err, "run events2")
		return fmt.Errorf("run events2: %w", err)
	}

	return nil
}

type updatedResourceName string

func (s *Scanner) processEvents(
	allEvents iter.Seq[drbdutils.Events2Result],
) iter.Seq[updatedResourceName] {
	return func(yield func(updatedResourceName) bool) {
		log := s.Log.WithValues("component", "DRBDEventProcessor")
		var online bool
		eventCount := 0
		processedCount := 0

		log.Debug("starting to process DRBD events stream")
		for ev := range allEvents {
			eventCount++
			var typedEvent *drbdutils.Event

			switch tev := ev.(type) {
			case *drbdutils.Event:
				typedEvent = tev
				log.Trace("received DRBD event", "event", tev, "eventCount", eventCount)
			case *drbdutils.UnparsedEvent:
				log.Warning(
					"unparsed event",
					"err", tev.Err,
					"line", tev.RawEventLine,
					"eventCount", eventCount,
				)
				continue
			default:
				log.Error(
					fmt.Errorf("unexpected event type: %v", tev),
					"unexpected event type",
					"eventCount", eventCount,
				)
				continue
			}

			if !online &&
				typedEvent.Kind == "exists" &&
				typedEvent.Object == "-" {
				online = true
				log.Info("DRBD events online", "eventCount", eventCount)
			}

			if !online {
				log.Trace("skipping event - not online yet", "eventCount", eventCount, "kind", typedEvent.Kind, "object", typedEvent.Object)
				continue
			}

			resourceName, ok := typedEvent.State["name"]
			if !ok {
				log.Debug("skipping event without name", "eventCount", eventCount, "event", typedEvent)
				continue
			}

			processedCount++
			log.Debug("yielding event", "event", typedEvent, "resourceName", resourceName, "processedCount", processedCount)
			if !yield(updatedResourceName(resourceName)) {
				log.Debug("event processing stopped by caller", "processedCount", processedCount)
				return
			}
		}
		log.Info("finished processing DRBD events stream", "totalEvents", eventCount, "processedEvents", processedCount)
	}
}

// ParseDRBDMinorNumber extracts the minor number from a DRBD device path
// It returns the minor number and a boolean indicating whether the device is a DRBD device
// Example: "/dev/drbd123" -> (123, true)
func ParseDRBDMinorNumber(devicePath string) (int, bool) {
	const drbdPrefix = "/dev/drbd"
	if after, ok := strings.CutPrefix(devicePath, drbdPrefix); ok {
		// Parse the minor number
		var minor int
		for _, r := range after {
			if r < '0' || r > '9' {
				return -1, false
			}
			minor = minor*10 + int(r-'0')
		}
		return minor, true
	}
	return -1, false
}
