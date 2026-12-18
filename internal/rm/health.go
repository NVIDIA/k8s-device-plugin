/*
 * Copyright (c) 2019-2022, NVIDIA CORPORATION.  All rights reserved.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY Type, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package rm

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NVIDIA/go-nvml/pkg/nvml"
	"k8s.io/klog/v2"
	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"
)

const (
	// envDisableHealthChecks defines the environment variable that is checked to determine whether healthchecks
	// should be disabled. If this envvar is set to "all" or contains the string "xids", healthchecks are
	// disabled entirely. If set, the envvar is treated as a comma-separated list of Xids to ignore. No Xids
	// are ignored by default.
	envDisableHealthChecks = "DP_DISABLE_HEALTHCHECKS"
	// envEnableHealthChecks defines the environment variable that is checked to
	// determine which XIDs should be explicitly enabled. XIDs specified here
	// override the ones specified in the `DP_DISABLE_HEALTHCHECKS`.
	// Note that this also allows individual XIDs to be selected when ALL XIDs
	// are disabled.
	envEnableHealthChecks = "DP_ENABLE_HEALTHCHECKS"
)

// eventWaitTimeoutMilliseconds bounds each wait for an NVML event so that the stop channel of the
// shared health watch is checked regularly.
const eventWaitTimeoutMilliseconds = 1000

// recoveryRecheckWindow is how long a GPU that read healthy on a critical XID keeps being rechecked.
// The driver can publish an updated recovery action after the XID notification, and there is no documented
// bound on that lag. It is a variable so that tests can shorten it.
// TODO: update this to the maximum confirmed duration a recovery action can lag behind an XID notification.
var recoveryRecheckWindow = 10 * time.Second

type gpuHealthState struct {
	gpu          nvml.Device
	healthy      bool      // Last health reported to kubelet.
	recheckUntil time.Time // Zero means no follow-up read is pending.
}

type placedDevice struct {
	parentUUID string
	device     *Device
}

func groupByParent(devices []placedDevice) map[string][]*Device {
	grouped := make(map[string][]*Device)
	for _, d := range devices {
		grouped[d.parentUUID] = append(grouped[d.parentUUID], d.device)
	}
	return grouped
}

// withHealth returns a copy of d with the specified health. Only ListAndWatch may write the health of
// the managed devices, so the health checks send copies and ListAndWatch applies them by ID.
func withHealth(d *Device, health string) *Device {
	c := d.DeepCopy()
	c.Health = health
	return c
}

// healthEvent is one result of an event set Wait that is delivered to every subscriber.
type healthEvent struct {
	data nvml.EventData
	ret  nvml.Return
}

// gpuRegistration records how a GPU was registered with the shared event set.
type gpuRegistration struct {
	gpu             nvml.Device
	supportedEvents uint64
	supportedRet    nvml.Return
	registerRet     nvml.Return
}

// healthWatch owns the only NVML event set in the process and the only goroutine that waits on it.
// With the mixed MIG strategy every profile is a separate resource, and concurrent
// nvmlEventSetWait calls on separate event sets for the same parent GPU spin a CPU core.
//
// A watch is started by its first subscriber and stopped when its last subscriber leaves. It is
// not restarted: each plugin (re)start constructs new resource managers and with them a new watch.
type healthWatch struct {
	nvml nvml.Interface

	startOnce sync.Once
	startErr  error
	eventSet  nvml.EventSet
	// registrations is written before the wait loop starts and is read-only afterwards.
	registrations map[string]gpuRegistration

	// subsMutex guards subs and stopped, so a subscribe cannot race the last unsubscribe.
	subsMutex sync.Mutex
	subs      map[*healthSubscription]struct{}
	stopped   bool
	stop      chan struct{}
	done      chan struct{}
}

func newHealthWatch(nvmllib nvml.Interface) *healthWatch {
	return &healthWatch{
		nvml:          nvmllib,
		registrations: make(map[string]gpuRegistration),
		subs:          make(map[*healthSubscription]struct{}),
		stop:          make(chan struct{}),
		done:          make(chan struct{}),
	}
}

// subscribe starts the watch if required and returns a subscription that receives every event.
func (w *healthWatch) subscribe() (*healthSubscription, error) {
	w.startOnce.Do(func() {
		w.startErr = w.start()
	})
	if w.startErr != nil {
		return nil, w.startErr
	}

	w.subsMutex.Lock()
	defer w.subsMutex.Unlock()
	if w.stopped {
		return nil, errors.New("health watch is already stopped")
	}
	sub := &healthSubscription{
		events: make(chan healthEvent),
		done:   make(chan struct{}),
	}
	w.subs[sub] = struct{}{}
	return sub, nil
}

// unsubscribe removes the subscription. Removing the last subscription stops the wait loop and
// blocks until the event set has been freed.
func (w *healthWatch) unsubscribe(sub *healthSubscription) {
	w.subsMutex.Lock()
	delete(w.subs, sub)
	close(sub.done)
	last := len(w.subs) == 0 && !w.stopped
	if last {
		w.stopped = true
		close(w.stop)
	}
	w.subsMutex.Unlock()

	if last {
		<-w.done
	}
}

func (w *healthWatch) start() error {
	ret := w.nvml.Init()
	if ret != nvml.SUCCESS {
		return fmt.Errorf("failed to initialize NVML: %v", ret)
	}

	eventSet, ret := w.nvml.EventSetCreate()
	if ret != nvml.SUCCESS {
		_ = w.nvml.Shutdown()
		return fmt.Errorf("failed to create event set: %v", ret)
	}

	count, ret := w.nvml.DeviceGetCount()
	if ret != nvml.SUCCESS {
		_ = eventSet.Free()
		_ = w.nvml.Shutdown()
		return fmt.Errorf("failed to get device count: %v", ret)
	}

	var uuids []string
	for i := range count {
		gpu, ret := w.nvml.DeviceGetHandleByIndex(i)
		if ret != nvml.SUCCESS {
			klog.Warningf("Unable to get handle for device at index %d: %v", i, ret)
			continue
		}
		uuid, ret := gpu.GetUUID()
		if ret != nvml.SUCCESS {
			klog.Warningf("Unable to get UUID for device at index %d: %v", i, ret)
			continue
		}

		supportedEvents, ret := gpu.GetSupportedEventTypes()
		reg := gpuRegistration{gpu: gpu, supportedEvents: supportedEvents, supportedRet: ret}
		// A GPU without recovery-action events gets no health checks, so it is not registered.
		if ret == nvml.SUCCESS && supportedEvents&nvml.EventTypeGpuRecoveryAction != 0 {
			uuids = append(uuids, uuid)
		}
		w.registrations[uuid] = reg
	}

	// NVML leaves an event set in an undefined state when RegisterEvents returns ERROR_UNKNOWN,
	// so the set is rebuilt without that GPU instead of breaking health checks for every GPU.
	for !w.registerEvents(eventSet, uuids) {
		_ = eventSet.Free()
		eventSet, ret = w.nvml.EventSetCreate()
		if ret != nvml.SUCCESS {
			_ = w.nvml.Shutdown()
			return fmt.Errorf("failed to create event set: %v", ret)
		}
	}
	w.eventSet = eventSet

	go w.run()
	return nil
}

// registerEvents registers the GPUs on eventSet, skipping any that already returned
// ERROR_UNKNOWN. It returns false if a GPU returns ERROR_UNKNOWN, leaving eventSet unusable.
func (w *healthWatch) registerEvents(eventSet nvml.EventSet, uuids []string) bool {
	eventMask := uint64(nvml.EventTypeXidCriticalError | nvml.EventTypeGpuRecoveryAction | nvml.EventTypeDoubleBitEccError | nvml.EventTypeSingleBitEccError)
	for _, uuid := range uuids {
		reg := w.registrations[uuid]
		if reg.registerRet == nvml.ERROR_UNKNOWN {
			continue
		}
		reg.registerRet = reg.gpu.RegisterEvents(eventMask&reg.supportedEvents, eventSet)
		w.registrations[uuid] = reg
		if reg.registerRet == nvml.ERROR_UNKNOWN {
			klog.Warningf("Registering events for %v left the event set in an undefined state; rebuilding it without this device", uuid)
			return false
		}
	}
	return true
}

func (w *healthWatch) run() {
	defer close(w.done)
	defer func() {
		if ret := w.eventSet.Free(); ret != nvml.SUCCESS {
			klog.Infof("Error freeing event set: %v", ret)
		}
		if ret := w.nvml.Shutdown(); ret != nvml.SUCCESS {
			klog.Infof("Error shutting down NVML: %v", ret)
		}
	}()

	for {
		select {
		case <-w.stop:
			return
		default:
		}

		e, ret := w.eventSet.Wait(eventWaitTimeoutMilliseconds)
		if ret == nvml.ERROR_TIMEOUT {
			continue
		}

		w.subsMutex.Lock()
		subs := make([]*healthSubscription, 0, len(w.subs))
		for sub := range w.subs {
			subs = append(subs, sub)
		}
		w.subsMutex.Unlock()

		// Sending outside the lock lets a subscriber that has stopped reading unsubscribe.
		for _, sub := range subs {
			select {
			case sub.events <- healthEvent{data: e, ret: ret}:
			case <-sub.done:
			}
		}
	}
}

// healthSubscription delivers every event from the shared wait loop to one plugin. The plugin
// must keep receiving from events until it unsubscribes, because the wait loop delivers to the
// subscribers in turn.
type healthSubscription struct {
	events chan healthEvent
	done   chan struct{}
}

// healthChecker holds the health-check state of the devices of one plugin.
type healthChecker struct {
	devices           Devices
	xids              disabledXIDs
	parentToDeviceMap map[string][]*Device

	// Track the last reported health via recovery action of each parent GPU.
	// Recovery-action events are ignored while a GPU is marked healthy, unless a recheck is pending.
	gpuStates map[string]*gpuHealthState

	// A device is queued only when its health differs from the last queued value, so repeated
	// failures such as a failing Wait cannot grow the queue of a plugin that is not being read.
	pending    []*Device
	lastQueued map[string]string
}

// CheckHealth performs health checks on a set of devices, writing device health updates to the 'health' channel
func (r *nvmlResourceManager) checkHealth(stop <-chan any, devices Devices, health chan<- *Device) error {
	xids := getDisabledHealthCheckXids()
	if xids.IsAllDisabled() {
		return nil
	}

	ret := r.nvml.Init()
	if ret != nvml.SUCCESS {
		if *r.config.Flags.FailOnInitError {
			return fmt.Errorf("failed to initialize NVML: %v", ret)
		}
		return nil
	}
	defer func() {
		ret := r.nvml.Shutdown()
		if ret != nvml.SUCCESS {
			klog.Infof("Error shutting down NVML: %v", ret)
		}
	}()

	klog.Infof("Ignoring the following XIDs for health checks: %v", xids)

	h := &healthChecker{
		devices:    devices,
		xids:       xids,
		gpuStates:  make(map[string]*gpuHealthState),
		lastQueued: make(map[string]string),
	}

	placedDevices := make([]placedDevice, 0, len(devices))
	for _, d := range devices {
		uuid, _, _, err := r.getDevicePlacement(d)
		if err != nil {
			klog.Warningf("Could not determine device placement for %v: %v; Marking it unhealthy.", d.ID, err)
			// Sent directly so the update is not lost if subscribing below fails. Blocking is
			// safe because this plugin has not yet joined the shared wait loop.
			select {
			case health <- withHealth(d, pluginapi.Unhealthy):
			case <-stop:
				return nil
			}
			h.lastQueued[d.ID] = pluginapi.Unhealthy
			continue
		}
		placedDevices = append(placedDevices, placedDevice{parentUUID: uuid, device: d})
	}
	h.parentToDeviceMap = groupByParent(placedDevices)

	// Subscribe only after the NVML placement lookups above: from here on this function must
	// keep receiving events, because the shared wait loop delivers to the subscribers in turn.
	sub, err := r.watch.subscribe()
	if err != nil {
		return err
	}
	defer r.watch.unsubscribe(sub)

	h.addGPUs(r.watch.registrations)

	for {
		// A nil channel disables the send case while nothing is pending.
		var send chan<- *Device
		var next *Device
		if len(h.pending) > 0 {
			send, next = health, h.pending[0]
		}

		select {
		case <-stop:
			return nil
		case send <- next:
			h.pending = h.pending[1:]
		case event := <-sub.events:
			h.handleEvent(event)
		case <-h.recheckDue():
			h.recheck()
		}
	}
}

func (h *healthChecker) setHealth(d *Device, status string) {
	if h.lastQueued[d.ID] == status {
		return
	}
	h.lastQueued[d.ID] = status
	h.pending = append(h.pending, withHealth(d, status))
}

// setRecoveryActionHealth reports the health implied by a GPU's recovery action for all of
// its devices, and returns whether they were marked healthy.
func (h *healthChecker) setRecoveryActionHealth(gpu nvml.Device, parentUUID string) bool {
	status := getGpuRecoveryActionHealth(gpu, parentUUID)
	for _, d := range h.parentToDeviceMap[parentUUID] {
		h.setHealth(d, status)
	}
	return status == pluginapi.Healthy
}

// addGPUs reports the initial health of the devices on each parent GPU from its event registration.
func (h *healthChecker) addGPUs(registrations map[string]gpuRegistration) {
	for parentUUID, subdevices := range h.parentToDeviceMap {
		reg, registered := registrations[parentUUID]
		switch {
		case !registered:
			klog.Infof("Marking device %v as unhealthy: not registered for health events", parentUUID)
			for _, d := range subdevices {
				h.setHealth(d, pluginapi.Unhealthy)
			}
		case reg.supportedRet != nvml.SUCCESS:
			klog.Infof("unable to determine the supported events for %v: %v; marking it as unhealthy", parentUUID, reg.supportedRet)
			for _, d := range subdevices {
				h.setHealth(d, pluginapi.Unhealthy)
			}
		case reg.supportedEvents&nvml.EventTypeGpuRecoveryAction == 0:
			klog.Warningf("Device %v does not support GPU recovery action events; skipping its health checks", parentUUID)
		case reg.registerRet == nvml.ERROR_NOT_SUPPORTED:
			klog.Warningf("Device %v is too old to support healthchecking.", parentUUID)
		case reg.registerRet != nvml.SUCCESS:
			klog.Infof("Marking device %v as unhealthy: %v", parentUUID, reg.registerRet)
			for _, d := range subdevices {
				h.setHealth(d, pluginapi.Unhealthy)
			}
		default:
			// Only GPUs that successfully registered for events are added to gpuStates.
			// A recovery action may be pending from before the plugin started. The XID that
			// caused it is unknown, so the ignorelist cannot be applied.
			h.gpuStates[parentUUID] = &gpuHealthState{
				gpu:     reg.gpu,
				healthy: h.setRecoveryActionHealth(reg.gpu, parentUUID),
			}
		}
	}
}

// recheck makes the follow-up read of every GPU whose recheck window has closed. A recovery
// action published without an event reaching the plugin is caught this way. This is in case an
// XID notification's recovery action change lags behind it.
func (h *healthChecker) recheck() {
	for parentUUID, state := range h.gpuStates {
		if state.recheckUntil.IsZero() || time.Now().Before(state.recheckUntil) {
			continue
		}
		state.recheckUntil = time.Time{}
		state.healthy = h.setRecoveryActionHealth(state.gpu, parentUUID)
	}
}

// recheckDue returns a channel that fires when the earliest recheck window closes. It returns
// nil, which blocks forever in a select, while no recheck window is open.
func (h *healthChecker) recheckDue() <-chan time.Time {
	var earliestRecheck time.Time
	for _, state := range h.gpuStates {
		if state.recheckUntil.IsZero() {
			continue
		}
		if earliestRecheck.IsZero() || state.recheckUntil.Before(earliestRecheck) {
			earliestRecheck = state.recheckUntil
		}
	}
	if earliestRecheck.IsZero() {
		return nil
	}
	return time.After(time.Until(earliestRecheck))
}

func (h *healthChecker) handleEvent(event healthEvent) {
	e, ret := event.data, event.ret
	if ret != nvml.SUCCESS {
		klog.Infof("Error waiting for event: %v; Marking all devices as unhealthy", ret)
		for _, d := range h.devices {
			h.setHealth(d, pluginapi.Unhealthy)
		}
		recordAllGPUStatesUnhealthy(h.gpuStates)
		return
	}

	if e.EventType != nvml.EventTypeXidCriticalError && e.EventType != nvml.EventTypeGpuRecoveryAction {
		klog.Infof("Skipping non-nvmlEventTypeXidCriticalError and non-nvmlEventTypeGpuRecoveryAction event: %+v", e)
		return
	}

	if e.EventType == nvml.EventTypeXidCriticalError && h.xids.IsDisabled(e.EventData) {
		klog.Infof("Skipping event %+v", e)
		return
	}

	klog.Infof("Processing event %+v", e)
	parentUUID, ret := e.Device.GetUUID()
	if ret != nvml.SUCCESS {
		// If we cannot reliably determine the device UUID, we mark all devices as unhealthy.
		klog.Infof("Failed to determine uuid for event %v: %v; Marking all devices as unhealthy.", e, ret)
		for _, d := range h.devices {
			h.setHealth(d, pluginapi.Unhealthy)
		}
		recordAllGPUStatesUnhealthy(h.gpuStates)
		return
	}

	state, exists := h.gpuStates[parentUUID]
	if !exists {
		klog.Infof("Ignoring event for unexpected device: %v", parentUUID)
		return
	}

	isCriticalXID := e.EventType == nvml.EventTypeXidCriticalError
	// Ignored XIDs were skipped above, and the recovery action they cause must stay ignored too.
	// A recovery-action event is therefore only read while the GPU is unhealthy, so the plugin can
	// report when it recovers, or while a recheck is pending after a critical XID.
	if !isCriticalXID && state.healthy && time.Now().After(state.recheckUntil) {
		return
	}
	state.healthy = h.setRecoveryActionHealth(e.Device, parentUUID)
	switch {
	case !state.healthy:
		state.recheckUntil = time.Time{}
	case isCriticalXID:
		// There is no ordering guarantee between XID and recovery action notifications. If the
		// recovery action lags behind the XID notification, this read returned a stale NONE.
		state.recheckUntil = time.Now().Add(recoveryRecheckWindow)
	}
}

// recordAllGPUStatesUnhealthy makes the next recovery-action event of every GPU read the action
// again, so that GPUs marked unhealthy by a global error can return to healthy.
func recordAllGPUStatesUnhealthy(gpuStates map[string]*gpuHealthState) {
	for _, state := range gpuStates {
		state.healthy = false
		state.recheckUntil = time.Time{}
	}
}

// getGpuRecoveryActionHealth returns the health that a GPU's current recovery action implies for its
// devices. A recovery action applies to the whole GPU, so all of its MIG devices follow it.
func getGpuRecoveryActionHealth(gpu nvml.Device, parentUUID string) string {
	action, err := getGpuRecoveryAction(gpu)
	switch {
	case err != nil:
		klog.Infof("Failed to read the GPU recovery action for %v: %v; marking its subdevices as unhealthy", parentUUID, err)
	case action == nvml.GPU_RECOVERY_ACTION_NONE:
		return pluginapi.Healthy
	case action == nvml.GPU_RECOVERY_ACTION_RECOVER_IMEX_DOMAIN:
		klog.Infof("NVML reports RECOVER_IMEX_DOMAIN for GPU %s; the IMEX domain requires recovery, treating this action as non-fatal for GPU scheduling", parentUUID)
		return pluginapi.Healthy
	default:
		klog.Infof("GPU recovery action %d present on %v; marking its subdevices as unhealthy", action, parentUUID)
	}
	return pluginapi.Unhealthy
}

// getGpuRecoveryAction returns the recovery action that the driver currently presents for a GPU.
func getGpuRecoveryAction(gpu nvml.Device) (nvml.DeviceGpuRecoveryAction, error) {
	values := []nvml.FieldValue{{FieldId: nvml.FI_DEV_GET_GPU_RECOVERY_ACTION}}
	if ret := gpu.GetFieldValues(values); ret != nvml.SUCCESS {
		return 0, fmt.Errorf("failed to get field values: %v", ret)
	}
	value := values[0]
	//nolint:gosec  // NVML return codes are small non-negative values.
	if ret := nvml.Return(value.NvmlReturn); ret != nvml.SUCCESS {
		return 0, fmt.Errorf("failed to get GPU recovery action: %v", ret)
	}
	if value.ValueType != uint32(nvml.VALUE_TYPE_UNSIGNED_INT) {
		return 0, fmt.Errorf("unexpected value type for GPU recovery action: %v", value.ValueType)
	}
	//nolint:gosec  // GPU recovery actions are small enum values.
	return nvml.DeviceGpuRecoveryAction(binary.NativeEndian.Uint32(value.Value[:4])), nil
}

const allXIDs = 0

// disabledXIDs stores a map of explicitly disabled XIDs.
// The special XID `allXIDs` indicates that all XIDs are disabled, but does
// allow for specific XIDs to be enabled even if this is the case.
type disabledXIDs map[uint64]bool

// Disabled returns whether XID-based health checks are disabled.
// These are considered if all XIDs have been disabled AND no other XIDs have
// been explcitly enabled.
func (h disabledXIDs) IsAllDisabled() bool {
	if allDisabled, ok := h[allXIDs]; !ok || !allDisabled {
		// At this point we wither have explicitly disabled XIDs or explicitly
		// enabled XIDs. Since ANY XID that's not specified is assumed enabled, we
		// return here.
		return false
	}
	// An XID the caller enabled explicitly is still checked for, even with
	// every other one disabled, so the health checks as a whole are not off.
	// getDisabledHealthCheckXids records such an XID as a false entry.
	for xid, disabled := range h {
		if xid != allXIDs && !disabled {
			return false
		}
	}
	return true
}

// IsDisabled checks whether the specified XID has been explicitly disalbled.
// An XID is considered disabled if it has been explicitly disabled, or all XIDs
// have been disabled.
func (h disabledXIDs) IsDisabled(xid uint64) bool {
	// Handle the case where enabled=all.
	if explicitAll, ok := h[allXIDs]; ok && !explicitAll {
		return false
	}
	// Handle the case where the XID has been specifically enabled (or disabled)
	if disabled, ok := h[xid]; ok {
		return disabled
	}
	// An XID nobody named is disabled exactly when all XIDs are. Asking
	// IsAllDisabled here would make such an XID checked for as soon as some
	// other XID is enabled by name.
	return h[allXIDs]
}

// getDisabledHealthCheckXids returns the XIDs that should be ignored.
// Here we combine the following (in order of precedence):
// * A list of explicitly disabled XIDs (including all XIDs)
// * A list of explicitly enabled XIDs (including all XIDs)
//
// Note that if an XID is explicitly enabled, this takes precedence over it
// having been disabled.
func getDisabledHealthCheckXids() disabledXIDs {
	disabled := newHealthCheckXIDs(
		// TODO: We should not read the envvar here directly, but instead
		// "upgrade" this to a top-level config option.
		strings.Split(strings.ToLower(os.Getenv(envDisableHealthChecks)), ",")...,
	)
	enabled := newHealthCheckXIDs(
		// TODO: We should not read the envvar here directly, but instead
		// "upgrade" this to a top-level config option.
		strings.Split(strings.ToLower(os.Getenv(envEnableHealthChecks)), ",")...,
	)

	// Explicitly ENABLE specific XIDs,
	for enabled := range enabled {
		disabled[enabled] = false
	}
	return disabled
}

// newHealthCheckXIDs converts a list of Xids to a healthCheckXIDs map.
// Special xid values 'all' and 'xids' return a special map that matches all
// xids.
// For other xids, these are converted to a uint64 values with invalid values
// being ignored.
func newHealthCheckXIDs(xids ...string) disabledXIDs {
	output := make(disabledXIDs)
	for _, xid := range xids {
		trimmed := strings.TrimSpace(xid)
		if trimmed == "all" || trimmed == "xids" {
			// TODO: We should have a different type for "all" and "all-except"
			return disabledXIDs{allXIDs: true}
		}
		if trimmed == "" {
			continue
		}
		id, err := strconv.ParseUint(trimmed, 10, 64)
		if err != nil {
			klog.Infof("Ignoring malformed Xid value %v: %v", trimmed, err)
			continue
		}

		output[id] = true
	}
	return output
}

// getDevicePlacement returns the placement of the specified device.
// For a MIG device the placement is defined by the 3-tuple <parent UUID, GI, CI>
// For a full device the returned 3-tuple is the device's uuid and 0xFFFFFFFF for the other two elements.
func (r *nvmlResourceManager) getDevicePlacement(d *Device) (string, uint32, uint32, error) {
	if !d.IsMigDevice() {
		return d.GetUUID(), 0xFFFFFFFF, 0xFFFFFFFF, nil
	}
	return r.getMigDeviceParts(d)
}

// getMigDeviceParts returns the parent GI and CI ids of the MIG device.
func (r *nvmlResourceManager) getMigDeviceParts(d *Device) (string, uint32, uint32, error) {
	if !d.IsMigDevice() {
		return "", 0, 0, fmt.Errorf("cannot get GI and CI of full device")
	}

	uuid := d.GetUUID()
	// For older driver versions, the call to DeviceGetHandleByUUID will fail for MIG devices.
	mig, ret := r.nvml.DeviceGetHandleByUUID(uuid)
	if ret != nvml.SUCCESS {
		// Fall back to parsing the legacy MIG UUID format (MIG-GPU-<parent-uuid>/<gi>/<ci>).
		// Modern drivers assign opaque MIG UUIDs that carry no placement information,
		// so if parsing fails the NVML error above must not be masked: it is the
		// actual reason the device placement could not be determined.
		parentUUID, gi, ci, err := parseMigDeviceUUID(uuid)
		if err != nil {
			return "", 0, 0, fmt.Errorf("failed to get MIG device handle for %s: %s; %w", uuid, nvml.ErrorString(ret), err)
		}
		return parentUUID, gi, ci, nil
	}
	parentHandle, ret := mig.GetDeviceHandleFromMigDeviceHandle()
	if ret != nvml.SUCCESS {
		return "", 0, 0, fmt.Errorf("failed to get parent device handle: %v", ret)
	}

	parentUUID, ret := parentHandle.GetUUID()
	if ret != nvml.SUCCESS {
		return "", 0, 0, fmt.Errorf("failed to get parent uuid: %v", ret)
	}
	gi, ret := mig.GetGpuInstanceId()
	if ret != nvml.SUCCESS {
		return "", 0, 0, fmt.Errorf("failed to get GPU Instance ID: %v", ret)
	}

	ci, ret := mig.GetComputeInstanceId()
	if ret != nvml.SUCCESS {
		return "", 0, 0, fmt.Errorf("failed to get Compute Instance ID: %v", ret)
	}
	//nolint:gosec  // We know that the values returned from Get*InstanceId are within the valid uint32 range.
	return parentUUID, uint32(gi), uint32(ci), nil
}

// parseMigDeviceUUID splits the MIG device UUID into the parent device UUID and ci and gi
func parseMigDeviceUUID(mig string) (string, uint32, uint32, error) {
	tokens := strings.SplitN(mig, "-", 2)
	if len(tokens) != 2 || tokens[0] != "MIG" {
		return "", 0, 0, fmt.Errorf("unable to parse UUID as MIG device")
	}

	tokens = strings.SplitN(tokens[1], "/", 3)
	if len(tokens) != 3 || !strings.HasPrefix(tokens[0], "GPU-") {
		return "", 0, 0, fmt.Errorf("unable to parse UUID as MIG device")
	}

	gi, err := toUint32(tokens[1])
	if err != nil {
		return "", 0, 0, fmt.Errorf("unable to parse UUID as MIG device")
	}

	ci, err := toUint32(tokens[2])
	if err != nil {
		return "", 0, 0, fmt.Errorf("unable to parse UUID as MIG device")
	}

	return tokens[0], gi, ci, nil
}

func toUint32(s string) (uint32, error) {
	u, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return 0, err
	}
	//nolint:gosec  // Since we parse s with a 32-bit size this will not overflow.
	return uint32(u), nil
}
