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
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/NVIDIA/go-nvml/pkg/nvml"
	"k8s.io/klog/v2"
	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"
)

const (
	// envDisableHealthChecks defines the environment variable that is checked to determine whether healthchecks
	// should be disabled. If this envvar is set to "all" or contains the string "xids", healthchecks are
	// disabled entirely. If set, the envvar is treated as a comma-separated list of Xids to ignore. Note that
	// this is in addition to the Application errors that are already ignored.
	envDisableHealthChecks = "DP_DISABLE_HEALTHCHECKS"
	// envEnableHealthChecks defines the environment variable that is checked to
	// determine which XIDs should be explicitly enabled. XIDs specified here
	// override the ones specified in the `DP_DISABLE_HEALTHCHECKS`.
	// Note that this also allows individual XIDs to be selected when ALL XIDs
	// are disabled.
	envEnableHealthChecks = "DP_ENABLE_HEALTHCHECKS"
)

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

func matchesMigEvent(deviceGI, deviceCI, eventGI, eventCI uint32) bool {
	giMatches := eventGI == nvml.GPU_INSTANCE_ID_ANY || deviceGI == eventGI
	ciMatches := eventCI == nvml.COMPUTE_INSTANCE_ID_ANY || deviceCI == eventCI
	return giMatches && ciMatches
}

// CheckHealth performs health checks on a set of devices, writing device health updates to the 'health' channel
func (r *nvmlResourceManager) checkHealth(stop <-chan any, devices Devices, health chan<- HealthEvent) error {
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

	eventSet, ret := r.nvml.EventSetCreate()
	if ret != nvml.SUCCESS {
		return fmt.Errorf("failed to create event set: %v", ret)
	}
	defer func() {
		_ = eventSet.Free()
	}()

	placedDevices := make([]placedDevice, 0, len(devices))
	deviceIDToGiMap := make(map[string]uint32)
	deviceIDToCiMap := make(map[string]uint32)
	// GPUs with recovery-action events, mapped to whether their last XID-triggered recovery action read marked them healthy.
	recoveryActionHealthy := make(map[string]bool)

	eventMask := uint64(nvml.EventTypeXidCriticalError | nvml.EventTypeGpuRecoveryAction | nvml.EventTypeDoubleBitEccError | nvml.EventTypeSingleBitEccError)
	for _, d := range devices {
		uuid, gi, ci, err := r.getDevicePlacement(d)
		if err != nil {
			klog.Warningf("Could not determine device placement for %v: %v; Marking it unhealthy.", d.ID, err)
			health <- HealthEvent{Device: d, Health: pluginapi.Unhealthy}
			continue
		}
		deviceIDToGiMap[d.ID] = gi
		deviceIDToCiMap[d.ID] = ci
		placedDevices = append(placedDevices, placedDevice{parentUUID: uuid, device: d})
	}
	parentToDeviceMap := groupByParent(placedDevices)

	for parentUUID, subdevices := range parentToDeviceMap {
		gpu, ret := r.nvml.DeviceGetHandleByUUID(parentUUID)
		if ret != nvml.SUCCESS {
			klog.Infof("unable to get device handle from UUID: %v; marking it as unhealthy", ret)
			for _, d := range subdevices {
				health <- HealthEvent{Device: d, Health: pluginapi.Unhealthy}
			}
			continue
		}

		supportedEvents, ret := gpu.GetSupportedEventTypes()
		if ret != nvml.SUCCESS {
			klog.Infof("unable to determine the supported events for %v: %v; marking it as unhealthy", parentUUID, ret)
			for _, d := range subdevices {
				health <- HealthEvent{Device: d, Health: pluginapi.Unhealthy}
			}
			continue
		}

		ret = gpu.RegisterEvents(eventMask&supportedEvents, eventSet)
		switch {
		case ret == nvml.ERROR_NOT_SUPPORTED:
			klog.Warningf("Device %v is too old to support healthchecking.", parentUUID)
		case ret != nvml.SUCCESS:
			klog.Infof("Marking device %v as unhealthy: %v", parentUUID, ret)
			for _, d := range subdevices {
				health <- HealthEvent{Device: d, Health: pluginapi.Unhealthy}
			}
		case supportedEvents&nvml.EventTypeGpuRecoveryAction != 0:
			// A recovery action may be pending from before the plugin started. The XID that
			// caused it is unknown, so the allowlist cannot be applied.
			recoveryActionHealthy[parentUUID] = sendGpuRecoveryActionHealth(stop, gpu, parentUUID, subdevices, health, gpu.GetPciInfo)
		}
	}

	for {
		select {
		case <-stop:
			return nil
		default:
		}

		e, ret := eventSet.Wait(5000)
		if ret == nvml.ERROR_TIMEOUT {
			continue
		}
		if ret != nvml.SUCCESS {
			klog.Infof("Error waiting for event: %v; Marking all devices as unhealthy", ret)
			for _, d := range devices {
				health <- HealthEvent{Device: d, Health: pluginapi.Unhealthy}
			}
			markRecoveryActionUnhealthy(recoveryActionHealthy)
			continue
		}

		if e.EventType != nvml.EventTypeXidCriticalError && e.EventType != nvml.EventTypeGpuRecoveryAction {
			klog.Infof("Skipping non-nvmlEventTypeXidCriticalError event: %+v", e)
			continue
		}

		if e.EventType == nvml.EventTypeXidCriticalError && xids.IsDisabled(e.EventData) {
			klog.Infof("Skipping event %+v", e)
			continue
		}

		klog.Infof("Processing event %+v", e)
		eventUUID, ret := e.Device.GetUUID()
		if ret != nvml.SUCCESS {
			// If we cannot reliably determine the device UUID, we mark all devices as unhealthy.
			klog.Infof("Failed to determine uuid for event %v: %v; Marking all devices as unhealthy.", e, ret)
			for _, d := range devices {
				health <- HealthEvent{Device: d, Health: pluginapi.Unhealthy}
			}
			markRecoveryActionUnhealthy(recoveryActionHealthy)
			continue
		}

		ds, exists := parentToDeviceMap[eventUUID]
		if !exists {
			klog.Infof("Ignoring event for unexpected device: %v", eventUUID)
			continue
		}

		if healthy, ok := recoveryActionHealthy[eventUUID]; ok {
			// If e is a non-allowlisted critical XID error, check current recovery action
			// and update GPU health.
			// If e is a recovery action event, only check current recovery action and update
			// GPU health if that GPU was previously marked unhealthy here/upon checkHealth init.
			if e.EventType == nvml.EventTypeXidCriticalError || !healthy {
				recoveryActionHealthy[eventUUID] = sendGpuRecoveryActionHealth(stop, e.Device, eventUUID, ds, health, e.Device.GetPciInfo)
			}
			// GPUs supporting recovery actions lose mig granularity.
			continue
		}

		for _, d := range ds {
			if d.IsMigDevice() {
				gi := deviceIDToGiMap[d.ID]
				ci := deviceIDToCiMap[d.ID]
				if !matchesMigEvent(gi, ci, e.GpuInstanceId, e.ComputeInstanceId) {
					continue
				}
				klog.Infof("Event for mig device %v (gi=%v, ci=%v)", d.ID, gi, ci)
			}

			klog.Infof("XidCriticalError: Xid=%d on Device=%s; marking device as unhealthy.", e.EventData, d.ID)
			health <- HealthEvent{Device: d, Health: pluginapi.Unhealthy}
		}
	}
}

// markRecoveryActionUnhealthy marks every GPU in recoveryActionHealthy as unhealthy.
func markRecoveryActionUnhealthy(recoveryActionHealthy map[string]bool) {
	for uuid := range recoveryActionHealthy {
		recoveryActionHealthy[uuid] = false
	}
}

// sendGpuRecoveryActionHealth marks the subdevices of a GPU healthy or unhealthy according to the GPU's
// current recovery action, and returns whether they were marked healthy. A recovery action applies to
// the whole GPU, so all of its MIG subdevices follow it. Sending stops once stop is closed.
func sendGpuRecoveryActionHealth(stop <-chan any, gpu nvml.Device, uuid string, devices []*Device, health chan<- HealthEvent, pciInfo ...func() (nvml.PciInfo, nvml.Return)) bool {
	status := pluginapi.Unhealthy
	action, err := getGpuRecoveryAction(gpu)
	switch {
	case err != nil:
		klog.Infof("Failed to read the GPU recovery action for %v: %v; marking its subdevices as unhealthy", uuid, err)
	case action == nvml.GPU_RECOVERY_ACTION_NONE:
		status = pluginapi.Healthy
	case action == nvml.GPU_RECOVERY_ACTION_RECOVER_IMEX_DOMAIN:
		pciBusID := "unknown"
		if len(pciInfo) > 0 {
			if info, ret := pciInfo[0](); ret == nvml.SUCCESS {
				pciBusID = int8Slice(info.BusId[:]).String()
			}
		}
		klog.Infof("NVML reports RECOVER_IMEX_DOMAIN for GPU %s (pciBusId=%s); the IMEX domain requires recovery, treating this action as non-fatal for GPU scheduling", uuid, pciBusID)
		status = pluginapi.Healthy
	default:
		klog.Infof("GPU recovery action %d present on %v; marking its subdevices as unhealthy", action, uuid)
	}
	for _, d := range devices {
		select {
		case health <- HealthEvent{Device: d, Health: status}:
		case <-stop:
			return false
		}
	}
	return status == pluginapi.Healthy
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
// * A list of hardcoded disabled XIDs
// * A list of explicitly enabled XIDs (including all XIDs)
//
// Note that if an XID is explicitly enabled, this takes precedence over it
// having been disabled either explicitly or implicitly.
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

	// Add the list of hardcoded disabled (ignored) XIDs:
	// FIXME: formalize the full list and document it.
	// https://docs.nvidia.com/deploy/xid-errors/latest/analyzing-xid-catalog.html
	// Application errors: the GPU should still be healthy
	ignoredXids := []uint64{
		13, // Graphics Engine Exception
		31, // GPU memory page fault
		32, // PBDMA Error
		43, // GPU stopped processing
		45, // Preemptive cleanup, due to previous errors
		68, // Video processor exception
		69, // Graphics Engine Class Error
	}
	for _, ignored := range ignoredXids {
		disabled[ignored] = true
	}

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
