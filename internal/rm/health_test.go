/**
# Copyright (c) 2021, NVIDIA CORPORATION.  All rights reserved.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.
**/

package rm

import (
	"encoding/binary"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NVIDIA/go-nvml/pkg/nvml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/klog/v2"
	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"
)

func TestNewHealthCheckXIDs(t *testing.T) {
	testCases := []struct {
		input    string
		expected disabledXIDs
	}{
		{
			expected: disabledXIDs{},
		},
		{
			input:    ",",
			expected: disabledXIDs{},
		},
		{
			input:    "not-an-int",
			expected: disabledXIDs{},
		},
		{
			input:    "68",
			expected: disabledXIDs{68: true},
		},
		{
			input:    "-68",
			expected: disabledXIDs{},
		},
		{
			input:    "68  ",
			expected: disabledXIDs{68: true},
		},
		{
			input:    "68,",
			expected: disabledXIDs{68: true},
		},
		{
			input:    ",68",
			expected: disabledXIDs{68: true},
		},
		{
			input:    "68,67",
			expected: disabledXIDs{67: true, 68: true},
		},
		{
			input:    "68,not-an-int,67",
			expected: disabledXIDs{67: true, 68: true},
		},
	}

	for i, tc := range testCases {
		t.Run(fmt.Sprintf("test case %d", i), func(t *testing.T) {
			xids := newHealthCheckXIDs(strings.Split(tc.input, ",")...)

			require.EqualValues(t, tc.expected, xids)
		})
	}
}

func TestGetDisabledHealthCheckXids(t *testing.T) {
	testCases := []struct {
		description         string
		enabled             string
		disabled            string
		expectedAllDisabled bool
		expectedContents    disabledXIDs
		expectedDisabled    map[uint64]bool
	}{
		{
			description:         "empty envvars disable nothing",
			expectedAllDisabled: false,
			expectedContents:    disabledXIDs{},
			expectedDisabled: map[uint64]bool{
				13: false,
				31: false,
				32: false,
				43: false,
				45: false,
				68: false,
				69: false,
			},
		},
		{
			description:         "disabled is all",
			disabled:            "all",
			expectedAllDisabled: true,
			expectedContents: disabledXIDs{
				0: true,
			},
			expectedDisabled: map[uint64]bool{
				13:  true,
				31:  true,
				32:  true,
				43:  true,
				45:  true,
				68:  true,
				69:  true,
				555: true,
			},
		},
		{
			description:         "disabled is xids",
			disabled:            "xids",
			expectedAllDisabled: true,
			expectedContents: disabledXIDs{
				0: true,
			},
			expectedDisabled: map[uint64]bool{
				13:  true,
				31:  true,
				32:  true,
				43:  true,
				45:  true,
				68:  true,
				69:  true,
				555: true,
			},
		},
		{
			description:         "enabled is all",
			enabled:             "all",
			expectedAllDisabled: false,
			expectedContents: disabledXIDs{
				0: false,
			},
			expectedDisabled: map[uint64]bool{
				13:  false,
				31:  false,
				32:  false,
				43:  false,
				45:  false,
				68:  false,
				69:  false,
				555: false,
			},
		},
		{
			description:         "enabled overrides disabled is all",
			disabled:            "all",
			enabled:             "79",
			expectedAllDisabled: false,
			expectedContents: disabledXIDs{
				0:  true,
				79: false,
			},
			expectedDisabled: map[uint64]bool{
				13:  true,
				31:  true,
				32:  true,
				43:  true,
				45:  true,
				68:  true,
				69:  true,
				79:  false,
				555: true,
			},
		},
		{
			description:         "enabled overrides disabled",
			disabled:            "11",
			enabled:             "11",
			expectedAllDisabled: false,
			expectedContents: disabledXIDs{
				11: false,
			},
			expectedDisabled: map[uint64]bool{
				11:  false,
				13:  false,
				31:  false,
				32:  false,
				43:  false,
				45:  false,
				68:  false,
				69:  false,
				555: false,
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			t.Setenv(envDisableHealthChecks, tc.disabled)
			t.Setenv(envEnableHealthChecks, tc.enabled)

			xids := getDisabledHealthCheckXids()
			require.EqualValues(t, tc.expectedContents, xids)
			require.Equal(t, tc.expectedAllDisabled, xids.IsAllDisabled())

			disabled := make(map[uint64]bool)
			for xid := range tc.expectedDisabled {
				disabled[xid] = xids.IsDisabled(xid)
			}
			require.Equal(t, tc.expectedDisabled, disabled)
		})
	}
}

func TestParseMigDeviceUUID(t *testing.T) {
	testCases := []struct {
		description    string
		uuid           string
		expectedParent string
		expectedGi     uint32
		expectedCi     uint32
		expectError    bool
	}{
		{
			description:    "legacy MIG UUID format",
			uuid:           "MIG-GPU-5c89852c-d268-c3f3-1b07-005d5ae1dc3f/3/0",
			expectedParent: "GPU-5c89852c-d268-c3f3-1b07-005d5ae1dc3f",
			expectedGi:     3,
			expectedCi:     0,
		},
		{
			description: "opaque MIG UUID format carries no placement information",
			uuid:        "MIG-30d00c09-8a98-59b8-8c1a-1d64b4ec3ad2",
			expectError: true,
		},
		{
			description: "full device UUID",
			uuid:        "GPU-5c89852c-d268-c3f3-1b07-005d5ae1dc3f",
			expectError: true,
		},
		{
			description: "legacy format with missing compute instance",
			uuid:        "MIG-GPU-5c89852c-d268-c3f3-1b07-005d5ae1dc3f/3",
			expectError: true,
		},
		{
			description: "legacy format with non-numeric instance ids",
			uuid:        "MIG-GPU-5c89852c-d268-c3f3-1b07-005d5ae1dc3f/a/b",
			expectError: true,
		},
		{
			description: "empty string",
			uuid:        "",
			expectError: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			parent, gi, ci, err := parseMigDeviceUUID(tc.uuid)
			if tc.expectError {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.expectedParent, parent)
			require.Equal(t, tc.expectedGi, gi)
			require.Equal(t, tc.expectedCi, ci)
		})
	}
}

// fakeNvmlLib supplies the GPU handle and event set used by the tests.
type fakeNvmlLib struct {
	nvml.Interface
	handle      nvml.Device
	ret         nvml.Return
	set         nvml.EventSet
	eventSetRet nvml.Return
}

func (*fakeNvmlLib) Init() nvml.Return                              { return nvml.SUCCESS }
func (*fakeNvmlLib) Shutdown() nvml.Return                          { return nvml.SUCCESS }
func (f *fakeNvmlLib) EventSetCreate() (nvml.EventSet, nvml.Return) { return f.set, f.eventSetRet }

func (f *fakeNvmlLib) DeviceGetHandleByUUID(string) (nvml.Device, nvml.Return) {
	return f.handle, f.ret
}

func (*fakeNvmlLib) DeviceGetCount() (int, nvml.Return) { return 1, nvml.SUCCESS }

func (f *fakeNvmlLib) DeviceGetHandleByIndex(int) (nvml.Device, nvml.Return) {
	return f.handle, nvml.SUCCESS
}

// fakeMigHandle is a minimal nvml.Device test double for a MIG device handle.
type fakeMigHandle struct {
	nvml.Device
	parentUUID string
	gi         int
	ci         int
}

func (f *fakeMigHandle) GetDeviceHandleFromMigDeviceHandle() (nvml.Device, nvml.Return) {
	return &fakeParentHandle{uuid: f.parentUUID}, nvml.SUCCESS
}

func (f *fakeMigHandle) GetGpuInstanceId() (int, nvml.Return) {
	return f.gi, nvml.SUCCESS
}

func (f *fakeMigHandle) GetComputeInstanceId() (int, nvml.Return) {
	return f.ci, nvml.SUCCESS
}

type fakeParentHandle struct {
	nvml.Device
	uuid string
	ret  nvml.Return
}

func (f *fakeParentHandle) GetUUID() (string, nvml.Return) {
	return f.uuid, f.ret
}

func TestGetMigDeviceParts(t *testing.T) {
	newMigDevice := func(uuid string) *Device {
		return &Device{
			ID:    uuid,
			Index: "0:0",
		}
	}

	testCases := []struct {
		description      string
		device           *Device
		nvmlRet          nvml.Return
		expectedParent   string
		expectedGi       uint32
		expectedCi       uint32
		expectError      bool
		expectedInErrMsg []string
	}{
		{
			description:    "placement resolved via NVML handle",
			device:         newMigDevice("MIG-30d00c09-8a98-59b8-8c1a-1d64b4ec3ad2"),
			nvmlRet:        nvml.SUCCESS,
			expectedParent: "GPU-5c89852c-d268-c3f3-1b07-005d5ae1dc3f",
			expectedGi:     3,
			expectedCi:     0,
		},
		{
			description:    "NVML lookup fails but legacy UUID format is parseable",
			device:         newMigDevice("MIG-GPU-5c89852c-d268-c3f3-1b07-005d5ae1dc3f/3/0"),
			nvmlRet:        nvml.ERROR_NOT_SUPPORTED,
			expectedParent: "GPU-5c89852c-d268-c3f3-1b07-005d5ae1dc3f",
			expectedGi:     3,
			expectedCi:     0,
		},
		{
			description: "NVML lookup fails for opaque UUID: the NVML error is surfaced",
			device:      newMigDevice("MIG-30d00c09-8a98-59b8-8c1a-1d64b4ec3ad2"),
			nvmlRet:     nvml.ERROR_NO_PERMISSION,
			expectError: true,
			expectedInErrMsg: []string{
				"MIG-30d00c09-8a98-59b8-8c1a-1d64b4ec3ad2",
				nvml.ErrorString(nvml.ERROR_NO_PERMISSION),
			},
		},
		{
			description: "full device is rejected",
			device: &Device{
				ID:    "GPU-5c89852c-d268-c3f3-1b07-005d5ae1dc3f",
				Index: "0",
			},
			nvmlRet:     nvml.SUCCESS,
			expectError: true,
			expectedInErrMsg: []string{
				"cannot get GI and CI of full device",
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			r := &nvmlResourceManager{
				nvml: &fakeNvmlLib{
					handle: &fakeMigHandle{
						parentUUID: "GPU-5c89852c-d268-c3f3-1b07-005d5ae1dc3f",
						gi:         3,
						ci:         0,
					},
					ret: tc.nvmlRet,
				},
			}

			parent, gi, ci, err := r.getMigDeviceParts(tc.device)
			if tc.expectError {
				require.Error(t, err)
				for _, msg := range tc.expectedInErrMsg {
					require.Contains(t, err.Error(), msg)
				}
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.expectedParent, parent)
			require.Equal(t, tc.expectedGi, gi)
			require.Equal(t, tc.expectedCi, ci)
		})
	}
}

func TestGroupByParent(t *testing.T) {
	parentA := "GPU-A"
	parentB := "GPU-B"

	deviceA0 := &Device{ID: "GPU-A::0"}
	deviceA1 := &Device{ID: "GPU-A::1"}
	deviceB0 := &Device{ID: "GPU-B::0"}

	grouped := groupByParent([]placedDevice{
		{parentUUID: parentA, device: deviceA0},
		{parentUUID: parentA, device: deviceA1},
		{parentUUID: parentB, device: deviceB0},
	})

	require.Equal(t, []*Device{deviceA0, deviceA1}, grouped[parentA])
	require.Equal(t, []*Device{deviceB0}, grouped[parentB])
}

// fakeFieldValuesDevice is a minimal nvml.Device test double that answers field
// value queries with a fixed result.
type fakeFieldValuesDevice struct {
	nvml.Device
	mu               sync.Mutex
	ret              nvml.Return
	value            nvml.FieldValue
	reads            int
	supportedEvents  uint64
	registeredEvents uint64
}

func (f *fakeFieldValuesDevice) GetFieldValues(values []nvml.FieldValue) nvml.Return {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	values[0] = f.value
	return f.ret
}

func (f *fakeFieldValuesDevice) GetSupportedEventTypes() (uint64, nvml.Return) {
	return f.supportedEvents, nvml.SUCCESS
}

func (f *fakeFieldValuesDevice) RegisterEvents(mask uint64, _ nvml.EventSet) nvml.Return {
	f.registeredEvents = mask
	return nvml.SUCCESS
}

// setRecoveryAction changes the action while checkHealth may be reading it.
func (f *fakeFieldValuesDevice) setRecoveryAction(action nvml.DeviceGpuRecoveryAction) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.value = recoveryActionValue(action)
}

func recoveryActionValue(action nvml.DeviceGpuRecoveryAction) nvml.FieldValue {
	value := nvml.FieldValue{ValueType: uint32(nvml.VALUE_TYPE_UNSIGNED_INT)}
	//nolint:gosec  // GPU recovery actions are small enum values.
	binary.NativeEndian.PutUint32(value.Value[:4], uint32(action))
	return value
}

func TestGetGpuRecoveryActionHealth(t *testing.T) {
	const parentUUID = "GPU-A"

	testCases := []struct {
		description string
		gpu         *fakeFieldValuesDevice
		expected    string
		wantLog     string
	}{
		{
			description: "no recovery action",
			gpu:         &fakeFieldValuesDevice{value: recoveryActionValue(nvml.GPU_RECOVERY_ACTION_NONE)},
			expected:    pluginapi.Healthy,
		},
		{
			description: "IMEX domain recovery",
			gpu:         &fakeFieldValuesDevice{value: recoveryActionValue(nvml.GPU_RECOVERY_ACTION_RECOVER_IMEX_DOMAIN)},
			expected:    pluginapi.Healthy,
			wantLog:     "RECOVER_IMEX_DOMAIN for GPU " + parentUUID,
		},
		{
			description: "GPU reset",
			gpu:         &fakeFieldValuesDevice{value: recoveryActionValue(nvml.GPU_RECOVERY_ACTION_GPU_RESET)},
			expected:    pluginapi.Unhealthy,
		},
		{
			description: "query fails",
			gpu:         &fakeFieldValuesDevice{ret: nvml.ERROR_INVALID_ARGUMENT},
			expected:    pluginapi.Unhealthy,
		},
		{
			description: "field fails",
			gpu:         &fakeFieldValuesDevice{value: nvml.FieldValue{NvmlReturn: uint32(nvml.ERROR_NOT_SUPPORTED)}},
			expected:    pluginapi.Unhealthy,
		},
		{
			description: "unexpected value type",
			gpu:         &fakeFieldValuesDevice{value: nvml.FieldValue{ValueType: uint32(nvml.VALUE_TYPE_DOUBLE)}},
			expected:    pluginapi.Unhealthy,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			var logs strings.Builder
			t.Cleanup(klog.CaptureState().Restore)
			klog.LogToStderr(false)
			klog.SetOutput(&logs)

			status := getGpuRecoveryActionHealth(tc.gpu, parentUUID)
			if tc.wantLog != "" {
				require.Contains(t, logs.String(), tc.wantLog)
			}
			require.Equal(t, tc.expected, status)
		})
	}
}

// requireHealthUpdate receives the next health update and checks that it is a
// copy of d with the specified health, leaving d itself unchanged.
func requireHealthUpdate(t *testing.T, health <-chan *Device, d *Device, status string) {
	t.Helper()
	update := <-health
	require.NotSame(t, d, update)
	require.Equal(t, d.ID, update.ID)
	require.Equal(t, status, update.Health)
	require.Empty(t, d.Health)
}

type waitResult struct {
	before func()
	event  nvml.EventData
	ret    nvml.Return
}

// fakeHealthEventSet is waited on by the shared health watch goroutine, not by checkHealth.
type fakeHealthEventSet struct {
	nvml.EventSet
	results []waitResult
	// ready is closed once checkHealth has subscribed, so that no result is delivered to nobody.
	ready chan struct{}
	// drained is closed once checkHealth has handled every result.
	drained     chan struct{}
	handshaken  bool
	drainClosed bool
}

// Wait precedes each result with a skipped event. checkHealth receives that event only after it
// has handled everything before it, so the hook of the next result cannot race with that handling.
func (s *fakeHealthEventSet) Wait(uint32) (nvml.EventData, nvml.Return) {
	<-s.ready
	if !s.handshaken {
		s.handshaken = true
		return nvml.EventData{EventType: nvml.EventTypeSingleBitEccError}, nvml.SUCCESS
	}
	if len(s.results) == 0 {
		if !s.drainClosed {
			s.drainClosed = true
			close(s.drained)
		}
		time.Sleep(time.Millisecond)
		return nvml.EventData{}, nvml.ERROR_TIMEOUT
	}
	s.handshaken = false
	next := s.results[0]
	s.results = s.results[1:]
	if next.before != nil {
		next.before()
	}
	return next.event, next.ret
}

func (*fakeHealthEventSet) Free() nvml.Return { return nvml.SUCCESS }

const healthTestGPU = "GPU-A"

func gpuWithRecoveryAction(action nvml.DeviceGpuRecoveryAction) *fakeFieldValuesDevice {
	return &fakeFieldValuesDevice{
		Device:          &fakeParentHandle{uuid: healthTestGPU},
		supportedEvents: nvml.EventTypeXidCriticalError | nvml.EventTypeGpuRecoveryAction,
		value:           recoveryActionValue(action),
	}
}

func recoveryEvent(gpu nvml.Device) nvml.EventData {
	return nvml.EventData{Device: gpu, EventType: nvml.EventTypeGpuRecoveryAction}
}

func xidEvent(gpu nvml.Device, xid uint64) nvml.EventData {
	return nvml.EventData{Device: gpu, EventType: nvml.EventTypeXidCriticalError, EventData: xid}
}

func checkHealthReports(t *testing.T, gpu *fakeFieldValuesDevice, disabled string, events []waitResult, want ...string) {
	t.Helper()
	t.Setenv(envDisableHealthChecks, disabled)
	t.Setenv(envEnableHealthChecks, "")
	device := &Device{ID: healthTestGPU}
	stop := make(chan any)
	set := &fakeHealthEventSet{results: events, ready: make(chan struct{}), drained: make(chan struct{})}
	lib := &fakeNvmlLib{handle: gpu, set: set}
	manager := &nvmlResourceManager{nvml: lib, watch: newHealthWatch(lib)}
	health := make(chan *Device, len(events)+1)
	done := make(chan error, 1)
	go func() {
		done <- manager.checkHealth(stop, Devices{device.ID: device}, health)
	}()

	waitForSubscribers(t, manager.watch, 1)
	close(set.ready)
	select {
	case <-set.drained:
	case <-time.After(5 * time.Second):
		t.Fatal("checkHealth did not handle every event")
	}
	require.Eventually(t, func() bool { return len(health) >= len(want) }, time.Second, time.Millisecond)
	close(stop)
	require.NoError(t, <-done)
	require.Len(t, health, len(want))
	for _, status := range want {
		requireHealthUpdate(t, health, device, status)
	}
}

// A failed event wait or UUID lookup makes the checker report a healthy GPU
// as unhealthy. The next recovery event must read the action again so the GPU
// can return to Healthy when the action is NONE.
func TestCheckHealthRecoversAfterGlobalError(t *testing.T) {
	for name, failure := range map[string]waitResult{
		"event wait fails":        {ret: nvml.ERROR_UNKNOWN},
		"event UUID lookup fails": {event: recoveryEvent(&fakeParentHandle{ret: nvml.ERROR_UNKNOWN})},
	} {
		t.Run(name, func(t *testing.T) {
			gpu := gpuWithRecoveryAction(nvml.GPU_RECOVERY_ACTION_NONE)
			checkHealthReports(t, gpu, "", []waitResult{failure, {event: recoveryEvent(gpu)}},
				pluginapi.Healthy, pluginapi.Unhealthy, pluginapi.Healthy)
			require.Equal(t, 2, gpu.reads)
		})
	}
}

// An XID disabled through DP_DISABLE_HEALTHCHECKS and the recovery event that
// follows it must not trigger a read, even with a drain pending. Any other XID
// must detect the drain. Once it clears, one recovery event restores health.
// A duplicate skips the read.
func TestCheckHealthXIDIgnorelistAndRecovery(t *testing.T) {
	gpu := gpuWithRecoveryAction(nvml.GPU_RECOVERY_ACTION_NONE)
	recovery := recoveryEvent(gpu)
	checkHealthReports(t, gpu, "43", []waitResult{
		{event: xidEvent(gpu, 43), before: func() {
			gpu.value = recoveryActionValue(nvml.GPU_RECOVERY_ACTION_DRAIN_AND_RESET)
		}},
		{event: recovery},
		{event: xidEvent(gpu, 79), before: func() {
			assert.Equal(t, 1, gpu.reads, "ignored XID and recovery event must skip the read")
		}},
		{event: recovery, before: func() {
			assert.Equal(t, 2, gpu.reads, "enabled XID must read the drain action")
			gpu.value = recoveryActionValue(nvml.GPU_RECOVERY_ACTION_NONE)
		}},
		{event: recovery, before: func() {
			assert.Equal(t, 3, gpu.reads, "first recovery event after the enabled XID must read NONE")
		}},
	}, pluginapi.Healthy, pluginapi.Unhealthy, pluginapi.Healthy)
	require.Equal(t, 3, gpu.reads, "duplicate recovery event must skip the read")
}

// A drain can start before the plugin does. The startup check must report
// the GPU as unhealthy, then a recovery event must restore it to healthy
// when the drain clears, even if the plugin never received an XID.
func TestCheckHealthRecoveryPendingAtStartup(t *testing.T) {
	gpu := gpuWithRecoveryAction(nvml.GPU_RECOVERY_ACTION_DRAIN_AND_RESET)
	checkHealthReports(t, gpu, "", []waitResult{
		{event: recoveryEvent(gpu), before: func() {
			gpu.value = recoveryActionValue(nvml.GPU_RECOVERY_ACTION_NONE)
		}},
	}, pluginapi.Unhealthy, pluginapi.Healthy)
	require.Equal(t, 2, gpu.reads)
}

// A GPU without recovery-action events is not registered and gets no health checks.
func TestCheckHealthSkipsGPUsWithoutRecoveryEvents(t *testing.T) {
	gpu := gpuWithRecoveryAction(nvml.GPU_RECOVERY_ACTION_NONE)
	gpu.supportedEvents = nvml.EventTypeXidCriticalError
	checkHealthReports(t, gpu, "", nil)
	require.Zero(t, gpu.registeredEvents)
	require.Zero(t, gpu.reads)
}

// The recovery action can lag behind the XID that causes it, so the read on the XID
// returns a stale NONE. The recovery event that follows must still be read
// while the GPU is marked healthy.
func TestCheckHealthRecoveryEventAfterStaleRead(t *testing.T) {
	gpu := gpuWithRecoveryAction(nvml.GPU_RECOVERY_ACTION_NONE)
	checkHealthReports(t, gpu, "", []waitResult{
		{event: xidEvent(gpu, 79)},
		{event: recoveryEvent(gpu), before: func() {
			gpu.value = recoveryActionValue(nvml.GPU_RECOVERY_ACTION_DRAIN_AND_RESET)
		}},
	}, pluginapi.Healthy, pluginapi.Unhealthy)
	require.Equal(t, 3, gpu.reads)
}

// If no recovery event follows a stale NONE, the follow-up read at the end of
// the recheck window must detect the action.
func TestCheckHealthFollowUpReadAfterRecheckWindow(t *testing.T) {
	window := recoveryRecheckWindow
	t.Cleanup(func() { recoveryRecheckWindow = window })
	recoveryRecheckWindow = 20 * time.Millisecond

	gpu := gpuWithRecoveryAction(nvml.GPU_RECOVERY_ACTION_NONE)
	checkHealthReports(t, gpu, "", []waitResult{
		{event: xidEvent(gpu, 79)},
		{ret: nvml.ERROR_TIMEOUT, before: func() {
			gpu.setRecoveryAction(nvml.GPU_RECOVERY_ACTION_DRAIN_AND_RESET)
			time.Sleep(2 * recoveryRecheckWindow)
		}},
	}, pluginapi.Healthy, pluginapi.Unhealthy)
	require.Equal(t, 3, gpu.reads)
}

// The follow-up read at the end of the recheck window happens only once. A
// recovery event that follows it must skip the read while the GPU stays healthy.
func TestCheckHealthRecheckWindowEndsAfterOneRead(t *testing.T) {
	window := recoveryRecheckWindow
	t.Cleanup(func() { recoveryRecheckWindow = window })
	recoveryRecheckWindow = 20 * time.Millisecond

	gpu := gpuWithRecoveryAction(nvml.GPU_RECOVERY_ACTION_NONE)
	checkHealthReports(t, gpu, "", []waitResult{
		{event: xidEvent(gpu, 79)},
		{ret: nvml.ERROR_TIMEOUT, before: func() {
			time.Sleep(2 * recoveryRecheckWindow)
		}},
		{event: recoveryEvent(gpu)},
	}, pluginapi.Healthy)
	require.Equal(t, 3, gpu.reads)
}

// An XID that already reads an action requiring recovery marks the GPU unhealthy
// and must not open a recheck window, so no follow-up read happens.
func TestCheckHealthNoRecheckWhenXIDReadsUnhealthy(t *testing.T) {
	window := recoveryRecheckWindow
	t.Cleanup(func() { recoveryRecheckWindow = window })
	recoveryRecheckWindow = 20 * time.Millisecond

	gpu := gpuWithRecoveryAction(nvml.GPU_RECOVERY_ACTION_NONE)
	checkHealthReports(t, gpu, "", []waitResult{
		{event: xidEvent(gpu, 79), before: func() {
			gpu.value = recoveryActionValue(nvml.GPU_RECOVERY_ACTION_DRAIN_AND_RESET)
		}},
		{ret: nvml.ERROR_TIMEOUT, before: func() {
			time.Sleep(2 * recoveryRecheckWindow)
		}},
	}, pluginapi.Healthy, pluginapi.Unhealthy)
	require.Equal(t, 2, gpu.reads)
}

// The MIG device IDs use the legacy format, so their placement is parsed from the ID when
// fakeNvmlLib cannot look up a MIG handle.
const (
	testMIG1 = "MIG-GPU-A/1/0"
	testMIG2 = "MIG-GPU-A/2/0"
)

// newMIGHealthTest returns a GPU, an event set that the test feeds, and an NVML library that
// places testMIG1 and testMIG2 on that GPU.
func newMIGHealthTest() (*fakeFieldValuesDevice, *healthEventSetStub, *fakeNvmlLib) {
	gpu := gpuWithRecoveryAction(nvml.GPU_RECOVERY_ACTION_NONE)
	set := &healthEventSetStub{events: make(chan healthEvent)}
	return gpu, set, &fakeNvmlLib{handle: gpu, ret: nvml.ERROR_NOT_FOUND, set: set}
}

// With mixed MIG profiles every profile is a separate plugin. They must share one waiter, and a
// recovery action read on an event applies to every profile on that GPU.
func TestHealthWatchSharesOneWaiterAcrossMixedMIGProfiles(t *testing.T) {
	gpu, set, lib := newMIGHealthTest()
	watch := newHealthWatch(lib)

	health1 := make(chan *Device, 2)
	health2 := make(chan *Device, 2)
	stop1 := startHealth(t, &nvmlResourceManager{nvml: lib, watch: watch},
		Devices{testMIG1: {ID: testMIG1, Index: "0:0"}}, health1)
	stop2 := startHealth(t, &nvmlResourceManager{nvml: lib, watch: watch},
		Devices{testMIG2: {ID: testMIG2, Index: "0:1"}}, health2)
	waitForSubscribers(t, watch, 2)
	requireHealth(t, health1, testMIG1, pluginapi.Healthy)
	requireHealth(t, health2, testMIG2, pluginapi.Healthy)

	gpu.setRecoveryAction(nvml.GPU_RECOVERY_ACTION_GPU_RESET)
	sendEvent(t, set, healthEvent{data: xidEvent(gpu, 79)})
	requireHealth(t, health1, testMIG1, pluginapi.Unhealthy)
	requireHealth(t, health2, testMIG2, pluginapi.Unhealthy)
	stop1()
	stop2()

	require.Equal(t, 1, set.maxWaiters, "concurrent waits on the same GPU spin a CPU core")
	require.Equal(t, int32(1), set.freeCount.Load(), "the last subscriber must free the event set")
}

func TestHealthWatchStalledSubscriberDoesNotBlockOthers(t *testing.T) {
	gpu, set, lib := newMIGHealthTest()
	watch := newHealthWatch(lib)

	// Nothing reads this channel, as when a plugin has no ListAndWatch stream.
	stalled := make(chan *Device)
	healthy := make(chan *Device, 1)
	defer startHealth(t, &nvmlResourceManager{nvml: lib, watch: watch},
		Devices{testMIG1: {ID: testMIG1, Index: "0:0"}}, stalled)()
	defer startHealth(t, &nvmlResourceManager{nvml: lib, watch: watch},
		Devices{testMIG2: {ID: testMIG2, Index: "0:1"}}, healthy)()
	waitForSubscribers(t, watch, 2)
	requireHealth(t, healthy, testMIG2, pluginapi.Healthy)

	// Each round changes the health of both plugins' devices. A blocking fan-out would stop at
	// the stalled plugin, so the healthy plugin would miss the later events.
	for range 3 {
		gpu.setRecoveryAction(nvml.GPU_RECOVERY_ACTION_GPU_RESET)
		sendEvent(t, set, healthEvent{data: xidEvent(gpu, 79)})
		requireHealth(t, healthy, testMIG2, pluginapi.Unhealthy)

		gpu.setRecoveryAction(nvml.GPU_RECOVERY_ACTION_NONE)
		sendEvent(t, set, healthEvent{data: recoveryEvent(gpu)})
		requireHealth(t, healthy, testMIG2, pluginapi.Healthy)
	}
}

// NVML leaves an event set in an undefined state when RegisterEvents returns ERROR_UNKNOWN, so
// one such GPU must not leave the other GPUs waiting on that set.
func TestHealthWatchRebuildsEventSetWithoutUnknownRegistration(t *testing.T) {
	lib := &registrationNvmlLib{gpus: []*registeringGPU{
		{uuid: "GPU-A"},
		{uuid: "GPU-B", registerRet: nvml.ERROR_UNKNOWN},
		{uuid: "GPU-C"},
	}}
	watch := newHealthWatch(lib)
	sub, err := watch.subscribe()
	require.NoError(t, err)
	watch.unsubscribe(sub)

	require.Len(t, lib.sets, 2)
	require.Equal(t, int32(1), lib.sets[0].freeCount.Load(), "the undefined event set must be freed")
	require.Equal(t, []string{"GPU-A", "GPU-C"}, lib.sets[1].registered)
	require.Equal(t, nvml.SUCCESS, watch.registrations["GPU-A"].registerRet)
	require.Equal(t, nvml.ERROR_UNKNOWN, watch.registrations["GPU-B"].registerRet)
	require.Equal(t, nvml.SUCCESS, watch.registrations["GPU-C"].registerRet)
}

// registrationNvmlLib returns a fixed list of GPUs and a new event set on each EventSetCreate.
type registrationNvmlLib struct {
	fakeNvmlLib
	gpus []*registeringGPU
	sets []*registrationEventSet
}

func (f *registrationNvmlLib) EventSetCreate() (nvml.EventSet, nvml.Return) {
	set := &registrationEventSet{}
	f.sets = append(f.sets, set)
	return set, nvml.SUCCESS
}

func (f *registrationNvmlLib) DeviceGetCount() (int, nvml.Return) { return len(f.gpus), nvml.SUCCESS }

func (f *registrationNvmlLib) DeviceGetHandleByIndex(i int) (nvml.Device, nvml.Return) {
	return f.gpus[i], nvml.SUCCESS
}

// registrationEventSet records the GPUs registered on it.
type registrationEventSet struct {
	healthEventSetStub
	registered []string
}

type registeringGPU struct {
	fakeParentHandle
	registerRet nvml.Return
}

func (*registeringGPU) GetSupportedEventTypes() (uint64, nvml.Return) {
	return nvml.EventTypeGpuRecoveryAction, nvml.SUCCESS
}

func (g *registeringGPU) RegisterEvents(_ uint64, set nvml.EventSet) nvml.Return {
	if g.registerRet != nvml.SUCCESS {
		return g.registerRet
	}
	s := set.(*registrationEventSet)
	s.registered = append(s.registered, g.uuid)
	return nvml.SUCCESS
}

func TestCheckHealthReportsEachDeviceOnce(t *testing.T) {
	_, set, lib := newMIGHealthTest()
	watch := newHealthWatch(lib)

	// The device without a placement is reported before subscribing, outside the queue.
	const unplaced = "MIG-unparseable"
	health := make(chan *Device)
	defer startHealth(t, &nvmlResourceManager{nvml: lib, watch: watch}, Devices{
		testMIG1: {ID: testMIG1, Index: "0:0"},
		unplaced: {ID: unplaced, Index: "0:1"},
	}, health)()
	requireHealth(t, health, unplaced, pluginapi.Unhealthy)
	waitForSubscribers(t, watch, 1)
	requireHealth(t, health, testMIG1, pluginapi.Healthy)

	// A failing Wait is retried immediately, so a plugin that is not being read can see many
	// events that each mark every device unhealthy.
	for range 100 {
		sendEvent(t, set, healthEvent{ret: nvml.ERROR_UNKNOWN})
	}

	requireHealth(t, health, testMIG1, pluginapi.Unhealthy)
	requireNoHealth(t, health)
}

// A device whose placement cannot be determined must still be reported unhealthy when the
// health watch fails to start and health checks stop.
func TestCheckHealthReportsPlacementFailureWhenSubscribeFails(t *testing.T) {
	lib := &fakeNvmlLib{ret: nvml.ERROR_NOT_FOUND, eventSetRet: nvml.ERROR_UNKNOWN}
	manager := &nvmlResourceManager{nvml: lib, watch: newHealthWatch(lib)}
	// Neither the handle lookup nor the legacy MIG UUID format yields a placement.
	device := &Device{ID: "MIG-unparseable", Index: "0:0"}

	health := make(chan *Device)
	done := make(chan error, 1)
	go func() {
		done <- manager.checkHealth(make(chan any), Devices{device.ID: device}, health)
	}()

	requireHealth(t, health, device.ID, pluginapi.Unhealthy)
	select {
	case err := <-done:
		require.ErrorContains(t, err, "failed to create event set")
	case <-time.After(time.Second):
		t.Fatal("checkHealth did not return")
	}
}

func sendEvent(t *testing.T, set *healthEventSetStub, event healthEvent) {
	t.Helper()
	select {
	case set.events <- event:
	case <-time.After(time.Second):
		t.Fatal("watcher stopped waiting for events")
	}
}

func requireHealth(t *testing.T, health <-chan *Device, id string, status string) {
	t.Helper()
	select {
	case d := <-health:
		require.Equal(t, id, d.ID)
		require.Equal(t, status, d.Health)
	case <-time.After(time.Second):
		t.Fatalf("device %s was not marked %s", id, status)
	}
}

func requireNoHealth(t *testing.T, health <-chan *Device) {
	t.Helper()
	select {
	case d := <-health:
		t.Fatalf("unexpected health update: %s marked %s", d.ID, d.Health)
	case <-time.After(50 * time.Millisecond):
	}
}

func waitForSubscribers(t *testing.T, watch *healthWatch, count int) {
	t.Helper()
	require.Eventually(t, func() bool {
		watch.subsMutex.Lock()
		defer watch.subsMutex.Unlock()
		return len(watch.subs) == count
	}, time.Second, 5*time.Millisecond)
}

func startHealth(t *testing.T, r *nvmlResourceManager, devices Devices, health chan<- *Device) func() {
	t.Helper()
	stop := make(chan any)
	done := make(chan error, 1)
	go func() {
		done <- r.checkHealth(stop, devices, health)
	}()
	return func() {
		close(stop)
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(2 * time.Second):
			t.Fatal("checkHealth did not return")
		}
	}
}

// healthEventSetStub delivers events sent on its channel and otherwise times out quickly. It
// records the largest number of concurrent Wait calls.
type healthEventSetStub struct {
	nvml.EventSet
	events    chan healthEvent
	freeCount atomic.Int32

	mu         sync.Mutex
	waiters    int
	maxWaiters int
}

func (e *healthEventSetStub) Wait(uint32) (nvml.EventData, nvml.Return) {
	e.mu.Lock()
	e.waiters++
	e.maxWaiters = max(e.maxWaiters, e.waiters)
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.waiters--
		e.mu.Unlock()
	}()

	select {
	case event := <-e.events:
		return event.data, event.ret
	case <-time.After(5 * time.Millisecond):
		return nvml.EventData{}, nvml.ERROR_TIMEOUT
	}
}

func (e *healthEventSetStub) Free() nvml.Return {
	e.freeCount.Add(1)
	return nvml.SUCCESS
}
