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

package interceptor

import (
	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

type Client = client.Client

// StrictClientBuilder provides a fluent interface for creating a strict client with operation validation
type StrictClientBuilder struct {
	scheme             *runtime.Scheme
	statusSubresources []client.Object
	handlingWithStatus []client.Object
	tracker            *OperationTracker
	logger             logr.Logger
}

// NewStrictClientBuilder creates a new StrictClientBuilder
func NewStrictClientBuilder(logger logr.Logger, scheme *runtime.Scheme) *StrictClientBuilder {
	return &StrictClientBuilder{
		scheme: scheme,
		logger: logger,
	}
}

// WithScheme sets the runtime scheme
func (b *StrictClientBuilder) WithScheme(scheme *runtime.Scheme) *StrictClientBuilder {
	b.scheme = scheme
	return b
}

// WithStatusSubresource adds objects that support status subresources
func (b *StrictClientBuilder) WithStatusSubresource(objects ...client.Object) *StrictClientBuilder {
	b.statusSubresources = append(b.statusSubresources, objects...)
	return b
}

// HandlingWithStatusSubresource adds objects that will be handled with status subresources
func (b *StrictClientBuilder) HandlingWithStatusSubresource(objects ...client.Object) *StrictClientBuilder {
	b.handlingWithStatus = append(b.handlingWithStatus, objects...)
	return b
}

// Build creates the StrictClient with the configured options
func (b *StrictClientBuilder) Build() *StrictClient {
	// Create operation tracker
	b.tracker = NewOperationTracker(GinkgoT(), b.logger.WithName("strictClient"), b.scheme)

	// Create strict client
	strictClient := &StrictClient{
		tracker:            b.tracker,
		logger:             b.logger.WithName("strictClient"),
		statusSubresources: b.statusSubresources,
		handlingWithStatus: b.handlingWithStatus,
	}

	// Register counters with the operation tracker
	strictClient.registerCounters()

	// Create fake client with interceptors
	fakeClient := fake.NewClientBuilder().
		WithScheme(b.scheme).
		WithStatusSubresource(b.statusSubresources...).
		WithStatusSubresource(b.handlingWithStatus...).
		WithInterceptorFuncs(b.tracker.CreateInterceptorFuncs()).
		Build()

	// Embed the fake client
	strictClient.Client = fakeClient
	return strictClient
}

// StrictClient provides operation validation methods
//
// Example usage of StrictClient:
//
//	strictClient := interceptor.NewStrictClientBuilder(logger, scheme).
//		WithStatusSubresource(
//			&corev1.PersistentVolume{},
//			&corev1.PersistentVolumeClaim{},
//			&storagev1.VolumeAttachment{},
//		).
//		HandlingWithStatusSubresource(&v1alpha1.VolumeAttachmentAvailability{}).
//		Build()
//
//	strictClient.SettingUp(func() {
//		// This should not trigger any operations
//		// Just some setup code
//	})
//
//	strictClient.Updating(func() {
//		// This should trigger exactly one update operation
//		// Example: updating a resource
//	})
//
//	strictClient.NotUpdating(func() {
//		// This should not trigger any update operations
//		// Example: read-only operations
//	})
type StrictClient struct {
	Client             // Embed the fake client to implement client.Client interface
	tracker            *OperationTracker
	logger             logr.Logger
	statusSubresources []client.Object
	handlingWithStatus []client.Object
	// Internal counters for validation
	updateCounter       int64
	statusUpdateCounter int64
	createCounter       int64
	deleteCounter       int64
	expectedCounter     int64
	setupCounter        int64
	unexpectedCounter   int64
}

// registerCounters registers the strict client's counters with the operation tracker
func (sc *StrictClient) registerCounters() {
	// The order is matter. This way we override counters

	// Register expected counter for read operations using status subresources
	sc.tracker.SetCountersWithStatus(AllOps, &sc.setupCounter, sc.statusSubresources...)
	sc.tracker.SetCountersWithStatus(ReadOps, &sc.expectedCounter, sc.statusSubresources...)

	// Register counters for objects that will be handled with status subresources
	sc.tracker.SetCounters(Update|Patch, &sc.updateCounter, sc.handlingWithStatus...)
	sc.tracker.SetStatusCounters(SubResourceUpdate|SubResourcePatch, &sc.statusUpdateCounter, sc.handlingWithStatus...)
	sc.tracker.SetCounters(Create, &sc.createCounter, sc.handlingWithStatus...)
	sc.tracker.SetCounters(Delete, &sc.deleteCounter, sc.handlingWithStatus...)

	sc.tracker.SetCountersWithStatus(ReadOps, &sc.expectedCounter, sc.handlingWithStatus...)

	// Register unexpected counter
	sc.tracker.SetUnexpectedCounter(&sc.unexpectedCounter)
}

// SettingUp executes a function and verifies no operations occurred
func (sc *StrictClient) SettingUp(fn func()) {
	sc.logger.Info("SettingUp: Verifying no operations occur")

	// Reset counters before execution
	sc.resetCounters()

	// Execute the function
	fn()

	// Verify no operations occurred
	sc.verifyNoUnexpectedOperations()
}

// Updating executes a function and verifies exactly one update operation occurred
func (sc *StrictClient) Updating(fn func()) {
	sc.logger.Info("Updating: Verifying exactly one update operation")

	// Reset counters before execution
	sc.resetCounters()

	// Execute the function
	fn()

	// Verify exactly one update operation occurred
	sc.verifySingleUpdate()
}

// ReconcilingNotChanging executes a function and verifies no update, create, delete operations occurred
func (sc *StrictClient) ReconcilingNotChanging(fn func()) {
	sc.logger.Info("NotUpdating: Verifying no update operations occur")

	// Reset counters before execution
	sc.resetCounters()

	// Execute the function
	fn()

	// Verify no update operations occurred
	sc.verifyNotChanging()
}

// ReconcilingStatusUpdating executes a function and verifies exactly one status update operation occurred
func (sc *StrictClient) ReconcilingStatusUpdating(fn func()) {
	sc.logger.Info("ReconcilingStatusUpdating: Verifying exactly one status update operation")

	// Reset counters before execution
	sc.resetCounters()

	// Execute the function
	fn()

	// Verify exactly one status update operation occurred
	sc.verifySingleStatusUpdate()
}

// ReconcilingUpdating executes a function and verifies exactly one resource update operation occurred
func (sc *StrictClient) ReconcilingUpdating(fn func()) {
	sc.logger.Info("ReconcilingUpdating: Verifying exactly one resource update operation")

	// Reset counters before execution
	sc.resetCounters()

	// Execute the function
	fn()

	// Verify exactly one resource update operation occurred
	sc.verifySingleResourceUpdate()
}

// ReconcilingCreating executes a function and verifies exactly one create operation occurred
func (sc *StrictClient) ReconcilingCreating(fn func()) {
	sc.logger.Info("ReconcilingCreating: Verifying exactly one create operation")

	// Reset counters before execution
	sc.resetCounters()

	// Execute the function
	fn()

	// Verify exactly one create operation occurred
	sc.verifySingleCreate()
}

// ReconcilingDeleting executes a function and verifies at least one delete operation occurred
func (sc *StrictClient) ReconcilingDeleting(fn func()) {
	sc.logger.Info("ReconcilingDeleting: Verifying at least one delete operation occurs")

	// Reset counters before execution
	sc.resetCounters()

	// Execute the function
	fn()

	// Verify at least one delete operation occurred
	sc.verifyAtLeastOneDelete()
}

// HandlingWatch executes a function and verifies that only create operations occurred
// HandlingWatch is used for watch handlers that should only create resources
func (sc *StrictClient) HandlingWatch(fn func()) {
	sc.logger.Info("HandlingWatch: Verifying that only create operations occur")

	// Reset counters before execution
	sc.resetCounters()

	// Execute the function
	fn()

	// Verify that only create operations occurred
	sc.verifyOnlyCreates()
}

// resetCounters resets all internal counters to zero
func (sc *StrictClient) resetCounters() {
	sc.updateCounter = 0
	sc.statusUpdateCounter = 0
	sc.createCounter = 0
	sc.deleteCounter = 0
	sc.expectedCounter = 0
	sc.setupCounter = 0
	sc.unexpectedCounter = 0
}

// verifyNoUnexpectedOperations verifies that no operations occurred
func (sc *StrictClient) verifyNoUnexpectedOperations() {
	Expect(sc.unexpectedCounter).To(Equal(int64(0)),
		"Expected no unexpected operations, but found %d", sc.unexpectedCounter)
}

// verifySingleUpdate verifies that at least one update operation occurred
func (sc *StrictClient) verifySingleUpdate() {
	// Check that each counter is 0 or 1, and at least one is 1
	Expect(sc.updateCounter).To(BeNumerically("<=", 1),
		"Expected update counter to be 0 or 1, but found %d", sc.updateCounter)
	Expect(sc.statusUpdateCounter).To(BeNumerically("<=", 1),
		"Expected status update counter to be 0 or 1, but found %d", sc.statusUpdateCounter)

	totalUpdates := sc.updateCounter + sc.statusUpdateCounter
	Expect(totalUpdates).To(BeNumerically(">=", 1),
		"Expected at least one update operation (regular or status), but found %d regular updates and %d status updates", sc.updateCounter, sc.statusUpdateCounter)

	sc.verifyNoUnexpectedOperations()
}

// verifyNotChanging verifies that no changing operations occurred (no updates, creates, or deletes)
func (sc *StrictClient) verifyNotChanging() {
	Expect(sc.updateCounter).To(Equal(int64(0)),
		"Expected no update operations, but found %d", sc.updateCounter)
	Expect(sc.statusUpdateCounter).To(Equal(int64(0)),
		"Expected no status update operations, but found %d", sc.statusUpdateCounter)
	Expect(sc.createCounter).To(Equal(int64(0)),
		"Expected no create operations, but found %d", sc.createCounter)
	Expect(sc.deleteCounter).To(Equal(int64(0)),
		"Expected no delete operations, but found %d", sc.deleteCounter)

	sc.verifyNoUnexpectedOperations()
}

// verifyAtLeastOneDelete verifies that at least one delete operation occurred
func (sc *StrictClient) verifyAtLeastOneDelete() {
	Expect(sc.deleteCounter).To(BeNumerically(">=", 1),
		"Expected at least one delete operation, but found %d", sc.deleteCounter)

	sc.verifyNoUnexpectedOperations()
}

// verifySingleStatusUpdate verifies that exactly one status update operation occurred and no other changes
func (sc *StrictClient) verifySingleStatusUpdate() {
	Expect(sc.statusUpdateCounter).To(Equal(int64(1)),
		"Expected exactly one status update operation, but found %d", sc.statusUpdateCounter)
	Expect(sc.updateCounter).To(Equal(int64(0)),
		"Expected no resource update operations, but found %d", sc.updateCounter)
	Expect(sc.createCounter).To(Equal(int64(0)),
		"Expected no create operations, but found %d", sc.createCounter)
	Expect(sc.deleteCounter).To(Equal(int64(0)),
		"Expected no delete operations, but found %d", sc.deleteCounter)

	sc.verifyNoUnexpectedOperations()
}

// verifySingleResourceUpdate verifies that exactly one resource update operation occurred and no other changes
func (sc *StrictClient) verifySingleResourceUpdate() {
	Expect(sc.updateCounter).To(Equal(int64(1)),
		"Expected exactly one resource update operation, but found %d", sc.updateCounter)
	Expect(sc.statusUpdateCounter).To(Equal(int64(0)),
		"Expected no status update operations, but found %d", sc.statusUpdateCounter)
	Expect(sc.createCounter).To(Equal(int64(0)),
		"Expected no create operations, but found %d", sc.createCounter)
	Expect(sc.deleteCounter).To(Equal(int64(0)),
		"Expected no delete operations, but found %d", sc.deleteCounter)

	sc.verifyNoUnexpectedOperations()
}

// verifySingleCreate verifies that exactly one create operation occurred and no other changes
func (sc *StrictClient) verifySingleCreate() {
	Expect(sc.createCounter).To(Equal(int64(1)),
		"Expected exactly one create operation, but found %d", sc.createCounter)
	Expect(sc.updateCounter).To(Equal(int64(0)),
		"Expected no update operations, but found %d", sc.updateCounter)
	Expect(sc.statusUpdateCounter).To(Equal(int64(0)),
		"Expected no status update operations, but found %d", sc.statusUpdateCounter)
	Expect(sc.deleteCounter).To(Equal(int64(0)),
		"Expected no delete operations, but found %d", sc.deleteCounter)

	sc.verifyNoUnexpectedOperations()
}

// verifyOnlyCreates verifies that only create operations occurred
func (sc *StrictClient) verifyOnlyCreates() {
	// Verify that only create operations occurred
	Expect(sc.updateCounter).To(Equal(int64(0)),
		"Expected no update operations in handling, but found %d", sc.updateCounter)
	Expect(sc.statusUpdateCounter).To(Equal(int64(0)),
		"Expected no status update operations in handling, but found %d", sc.statusUpdateCounter)
	Expect(sc.deleteCounter).To(Equal(int64(0)),
		"Expected no delete operations in handling, but found %d", sc.deleteCounter)

	// Verify that at least one create operation occurred
	Expect(sc.createCounter).To(BeNumerically(">=", 1),
		"Expected at least one create operation in handling, but found %d", sc.createCounter)

	sc.verifyNoUnexpectedOperations()
}

// ClearCounters clears all counters
func (sc *StrictClient) ClearCounters() {
	sc.resetCounters()
}
