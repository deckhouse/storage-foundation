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

// cspell:words DEVLINKS MPATH devlink

//go:generate go tool mockgen -write_source_comment -copyright_file=../../copyright.txt -destination=../mocks/mock_monitor.go -source=monitor.go -package=mocks

package scanner

import (
	"context"
	"errors"
	"time"

	"github.com/pilebones/go-udev/crawler"
	"github.com/pilebones/go-udev/netlink"

	"github.com/deckhouse/sds-common-lib/fs"
	sdslogger "github.com/deckhouse/sds-common-lib/logger"
	"github.com/deckhouse/sds-replicated-volume/images/agent/pkg/drbdutils"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/drbd"
	"github.com/deckhouse/storage-foundation/images/storage-status-agent/internal/kmsg"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/config"
)

// Monitor implements the Monitor interface
type Monitor struct {
	log            sdslogger.Logger
	cfg            *config.Config
	listener       MonitorListener
	drbdEventsChan <-chan drbd.Event
	fileSystem     fs.OS
}

// NewMonitor creates a new monitor instance
func NewMonitor(log sdslogger.Logger, cfg *config.Config, listener MonitorListener, drbdEventsChan <-chan drbd.Event, fileSystem fs.OS) *Monitor {
	return &Monitor{
		log:            log.Named("monitor"),
		listener:       listener,
		cfg:            cfg,
		drbdEventsChan: drbdEventsChan,
		fileSystem:     fileSystem,
	}
}

// Start begins monitoring udev events and file system changes
func (m *Monitor) Start(ctx context.Context) error {
	log := m.log
	log.Info("starts the work")
	if stopper, ok := m.listener.(interface{ Stop() }); ok {
		defer stopper.Stop()
	}

	udevMonitorConnection := new(netlink.UEventConn)
	if err := udevMonitorConnection.Connect(netlink.UdevEvent); err != nil {
		log.Error("Failed to connect to Netlink", sdslogger.Err(err))
		return err
	}
	defer func() {
		err := udevMonitorConnection.Close()
		if err != nil {
			log.Error("Closing udev monitor connection", sdslogger.Err(err))
		}
	}()

	log.Debug("system socket connection succeeded")

	matcher := &netlink.RuleDefinitions{
		Rules: []netlink.RuleDefinition{
			{
				Env: map[string]string{
					"SUBSYSTEM": "block",
				},
			},
			{
				Env: map[string]string{
					"SUBSYSTEM": "scsi",
				},
			},
			{
				Env: map[string]string{
					"SUBSYSTEM": "disk",
				},
			},
			{
				Env: map[string]string{
					"SUBSYSTEM": "nvme",
				},
			},
			{
				Env: map[string]string{
					"SUBSYSTEM": "storage",
				},
			},
		},
	}

	// Monitor usage [example](https://github.com/pilebones/go-udev/blob/master/netlink/conn_test.go)
	// Buffered so the monitor goroutine can hand over the error it hits on the
	// closed socket after Start has returned and nobody reads the channel.
	udevMonitorErrors := make(chan error, 1)
	udevMonitorQueue := make(chan netlink.UEvent)
	udevMonitorQuit := udevMonitorConnection.Monitor(udevMonitorQueue, udevMonitorErrors, matcher)
	defer func() {
		if udevMonitorQuit != nil {
			log.Trace("Closing monitor quit channel")
			close(udevMonitorQuit)
		}

		if udevMonitorQueue != nil {
			// TODO: we should fix [here](https://github.com/pilebones/go-udev/blob/master/netlink/conn.go#L175).
			log.Trace("Not waiting for udev monitor finished")

			// wait for monitor quits consuming errors
			// before it's fixed we can't do that because monitor is not closing the channel
			// loop:
			// 	for {
			// 		select {
			// 		case err := <-udevMonitorErrors:
			// 			if !errors.Is(err, ctx.Err()) {
			// 				log.Error(err, "Monitor error received while exiting")
			// 			}
			// 		case _, opened := <-udevMonitorQueue:
			// 			if !opened {
			// 				break loop
			// 			}
			// 		}
			// 	}
		}

		// The error channel stays open: the monitor goroutine is still running
		// and sends to it once the connection is closed, so closing it here
		// panics with "send on closed channel".
	}()

	log.Info("start to listen to events")

	// use udev crawler for initial fill. Usage [example](https://github.com/pilebones/go-udev/blob/master/crawler/device_test.go)
	udevCrawlerQueue := make(chan crawler.Device)
	udevCrawlerErrors := make(chan error)
	udevCrawlerQuit := crawler.ExistingDevices(udevCrawlerQueue, udevCrawlerErrors, matcher)
	udevCrawlerDevices := make([]crawler.Device, 0)
	defer func() {
		if udevCrawlerQuit != nil {
			log.Trace("Closing crawler quit channel")
			close(udevCrawlerQuit)
		}

		if udevCrawlerQueue != nil {
			log.Trace("Waiting for crawler quits consuming errors")
		loop:
			for {
				select {
				case err := <-udevCrawlerErrors:
					if !errors.Is(err, ctx.Err()) {
						log.Error("Crawler error received while exiting", sdslogger.Err(err))
					}
				case _, opened := <-udevCrawlerQueue:
					if !opened {
						break loop
					}
				}
			}
		}

		if udevCrawlerErrors != nil {
			log.Trace("Closing the crawler error channel after the queue closed")
			close(udevCrawlerErrors)
		}
	}()

	// Start kernel message stream if scanner is available
	kernelMsgChan := kmsg.StartKernelMessageStream(ctx, log, m.fileSystem)
	log.Info("Started kernel message stream")

	const udevRescanDelay = 1 * time.Second
	const idleRescanDelay = 10 * time.Second
	scanMountsTimer := time.NewTimer(udevRescanDelay)
	defer scanMountsTimer.Stop()

	// Setup DRBD events throttling
	const drbdRescanDelay = 1 * time.Second
	const drbdIdleRescanDelay = 10 * time.Second
	var drbdStatusTimer *time.Timer
	var hasDRBD bool

	if m.drbdEventsChan != nil {
		drbdStatusTimer = time.NewTimer(drbdIdleRescanDelay)
		defer drbdStatusTimer.Stop()
		hasDRBD = true
		log.Info("DRBD monitoring enabled")
	} else {
		// DRBD is not available - initialize cache with empty status
		log.Info("DRBD not available, initializing with empty status")
		m.listener.OnDRBDStatus(drbdutils.StatusResult{})
	}
	for {
		select {
		case <-ctx.Done():
			log.Info("context canceled, stopping monitor and crawler")
			if udevMonitorQuit != nil {
				close(udevMonitorQuit)
				udevMonitorQuit = nil
			}
			if udevCrawlerQuit != nil {
				close(udevCrawlerQuit)
				udevCrawlerQuit = nil
			}
			return ctx.Err()
		case event, opened := <-udevMonitorQueue:
			if !opened {
				udevMonitorQueue = nil

				close(udevMonitorErrors)

				close(udevMonitorQuit)
				udevMonitorQuit = nil

				err := errors.New("EventChan has been closed when monitor udev event")
				log.Error("unable to read from the event channel", sdslogger.Err(err))
				return err
			}

			log := log.With("udevEvent", event)
			scanMountsTimer.Reset(udevRescanDelay)
			subsystem := event.Env["SUBSYSTEM"]

			// Log subsystem-specific information
			eventType := "udev event"

			switch subsystem {
			case "block":
				eventType = "block device event"
				switch event.Env["DEVTYPE"] {
				case "disk":
					eventType = "disk event"
				case "partition":
					eventType = "partition event"
				}
			case "scsi":
				eventType = "SCSI device event"
			case "disk":
				eventType = "disk subsystem event"
			case "nvme":
				eventType = "NVMe device event"
			case "storage":
				eventType = "storage subsystem event"
			}

			log.Trace("udev event received",
				"eventType", eventType) // cspell: ignore DEVNAME DEVPATH DEVTYPE DRIVER
			// Process udev event via callback
			m.listener.HandleUdevEvent(&event)

			// schedule ScanMounts
			scanMountsTimer.Reset(udevRescanDelay)

		case err := <-udevMonitorErrors:
			log.Error("udev monitor event error. Restarting", sdslogger.Err(err))
			return err

		case device, opened := <-udevCrawlerQueue:
			if opened {
				log.Trace("Crawler udev found", "device", device)
				udevCrawlerDevices = append(udevCrawlerDevices, device)
			} else {
				log.Trace("udev crawler is done scanning.")
				udevCrawlerQueue = nil

				m.listener.FillUdevDataCache(udevCrawlerDevices)
				udevCrawlerDevices = nil

				close(udevCrawlerErrors)
				udevCrawlerErrors = nil

				close(udevCrawlerQuit)
				udevCrawlerQuit = nil

				// we can't do that because it will never read at this point
				// udevCrawlerQuit <- struct{}{}
			}
		case err := <-udevCrawlerErrors:
			log.Error("udev crawler event error. Restarting", sdslogger.Err(err))
			return err

		case <-scanMountsTimer.C:
			log.Info("events ran out. Start to fill the cache")
			err := m.listener.ScanMounts(ctx)
			if err != nil {
				log.Error("unable to fill the cache after all events passed. Retry", sdslogger.Err(err))
			} else {
				log.Info("successfully filled the cache after all events passed")
			}
			// Always reset the timer to continue periodic scanning
			scanMountsTimer.Reset(idleRescanDelay)

		case kernelMsg := <-kernelMsgChan:
			// Handle kernel messages from the channel
			switch {
			case kernelMsg.Device != "":
				log.Info("Kernel message received",
					"device", kernelMsg.Device,
					"message", kernelMsg.Message,
					"kernel_time", kernelMsg.Time)

				// A kernel message naming a device (I/O errors, filesystem
				// errors, remount-ro, etc.) is exactly the kind of event that
				// can precede or explain a filesystem health change, so treat
				// it the same way as a udev event and bring the next
				// ScanMounts forward instead of waiting for the idle timer.
				scanMountsTimer.Reset(udevRescanDelay)

			case kernelMsg.Relevant:
				log.Info("Storage backend event received (no local device to correlate)",
					"message", kernelMsg.Message,
					"kernel_time", kernelMsg.Time)

				// A Ceph OSD/MDS state change (e.g. "osd4 down") can't be
				// tied to a specific mount point, but it means something on
				// this node's RBD/CephFS mounts may just have gone bad, so
				// still bring the next ScanMounts forward rather than
				// dropping the signal entirely.
				scanMountsTimer.Reset(udevRescanDelay)

			default:
				log.Trace("Kernel message received (no device)",
					"message", kernelMsg.Message,
					"time", kernelMsg.Time)
			}

		case <-m.getDRBDTimerChannel(drbdStatusTimer):
			if !hasDRBD {
				continue
			}
			log.Info("DRBD status check timer fired")
			// Process DRBD status change
			if status, err := drbdutils.ExecuteStatus(ctx, ""); err != nil {
				log.Error("Failed to get DRBD status", sdslogger.Err(err))
			} else {
				m.listener.OnDRBDStatus(status)
			}
			// Reset timer to continue periodic scanning
			if drbdStatusTimer != nil {
				drbdStatusTimer.Reset(drbdIdleRescanDelay)
			}

		case drbdEvent, open := <-m.drbdEventsChan:
			if !hasDRBD {
				continue
			}
			if !open {
				log.Debug("DRBD events channel closed, restarting agent")
				drbdStatusTimer = nil
				return errors.New("DRBD channel closed")
			}
			log.Info("DRBD change event received", "resource", drbdEvent.ResourceName)
			// Reset timer to throttle the status check
			if drbdStatusTimer != nil {
				drbdStatusTimer.Reset(drbdRescanDelay)
			}
		}
	}
}

// getDRBDTimerChannel returns a channel that receives from the timer, or a nil channel if timer is nil
func (m *Monitor) getDRBDTimerChannel(timer *time.Timer) <-chan time.Time {
	if timer == nil {
		// Return a nil channel that will never receive anything
		return nil
	}
	return timer.C
}
