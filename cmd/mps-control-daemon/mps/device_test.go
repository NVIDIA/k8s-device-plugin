/**
# Copyright 2024 NVIDIA CORPORATION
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

package mps

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDevice(t *testing.T) {
	testCases := []struct {
		description             string
		input                   mpsDevice
		expectedIsAtLeastVolta  bool
		expectedIsAtLeastAmpere bool
		expectedMaxClients      int
		expectedAssertReplicas  error
	}{
		{
			description: "leading v ignored",
			input: mpsDevice{
				ComputeCapability: "v7.5",
			},
			expectedIsAtLeastVolta:  true,
			expectedIsAtLeastAmpere: false,
			expectedMaxClients:      48,
		},
		{
			description: "no-leading v supported",
			input: mpsDevice{
				ComputeCapability: "7.5",
			},
			expectedIsAtLeastVolta:  true,
			expectedIsAtLeastAmpere: false,
			expectedMaxClients:      48,
		},
		{
			description: "pre-volta clients",
			input: mpsDevice{
				ComputeCapability: "6.1",
			},
			expectedIsAtLeastVolta:  false,
			expectedIsAtLeastAmpere: false,
			expectedMaxClients:      16,
		},
		{
			description: "volta clients",
			input: mpsDevice{
				ComputeCapability: "7.0",
			},
			expectedIsAtLeastVolta:  true,
			expectedIsAtLeastAmpere: false,
			expectedMaxClients:      48,
		},
		{
			description: "volta clients max",
			input: mpsDevice{
				ComputeCapability: "7.2",
				Replicas:          48,
			},
			expectedIsAtLeastVolta:  true,
			expectedIsAtLeastAmpere: false,
			expectedMaxClients:      48,
		},
		{
			description: "turing clients remain at 48",
			input: mpsDevice{
				ComputeCapability: "7.5",
				Replicas:          48,
			},
			expectedIsAtLeastVolta:  true,
			expectedIsAtLeastAmpere: false,
			expectedMaxClients:      48,
		},
		{
			description: "turing clients exceeded",
			input: mpsDevice{
				ComputeCapability: "7.5",
				Replicas:          49,
			},
			expectedIsAtLeastVolta:  true,
			expectedIsAtLeastAmpere: false,
			expectedMaxClients:      48,
			expectedAssertReplicas:  errInvalidDevice,
		},
		{
			description: "ampere clients",
			input: mpsDevice{
				ComputeCapability: "8.0",
			},
			expectedIsAtLeastVolta:  true,
			expectedIsAtLeastAmpere: true,
			expectedMaxClients:      60,
		},
		{
			description: "ampere clients max",
			input: mpsDevice{
				ComputeCapability: "8.0",
				Replicas:          60,
			},
			expectedIsAtLeastVolta:  true,
			expectedIsAtLeastAmpere: true,
			expectedMaxClients:      60,
		},
		{
			description: "post-ampere clients",
			input: mpsDevice{
				ComputeCapability: "9.0",
			},
			expectedIsAtLeastVolta:  true,
			expectedIsAtLeastAmpere: true,
			expectedMaxClients:      60,
		},
		{
			description: "two-digit major version",
			input: mpsDevice{
				ComputeCapability: "10.0",
			},
			expectedIsAtLeastVolta:  true,
			expectedIsAtLeastAmpere: true,
			expectedMaxClients:      60,
		},
		{
			description: "empty compute capability",
			input: mpsDevice{
				ComputeCapability: "",
			},
			expectedIsAtLeastVolta:  false,
			expectedIsAtLeastAmpere: false,
			expectedMaxClients:      16,
		},
		{
			description: "empty compute capability allows pre-volta replicas",
			input: mpsDevice{
				ComputeCapability: "",
				Replicas:          2,
			},
			expectedIsAtLeastVolta:  false,
			expectedIsAtLeastAmpere: false,
			expectedMaxClients:      16,
		},
		{
			description: "empty compute capability rejects more than pre-volta replicas",
			input: mpsDevice{
				ComputeCapability: "",
				Replicas:          17,
			},
			expectedIsAtLeastVolta:  false,
			expectedIsAtLeastAmpere: false,
			expectedMaxClients:      16,
			expectedAssertReplicas:  errInvalidDevice,
		},
		{
			description: "invalid compute capability",
			input: mpsDevice{
				ComputeCapability: "abc",
			},
			expectedIsAtLeastVolta:  false,
			expectedIsAtLeastAmpere: false,
			expectedMaxClients:      16,
		},
		{
			description: "major version without a minor is rejected",
			input: mpsDevice{
				ComputeCapability: "7",
			},
			expectedIsAtLeastVolta:  false,
			expectedIsAtLeastAmpere: false,
			expectedMaxClients:      16,
		},
		{
			description: "empty minor version is rejected",
			input: mpsDevice{
				ComputeCapability: "7.",
			},
			expectedIsAtLeastVolta:  false,
			expectedIsAtLeastAmpere: false,
			expectedMaxClients:      16,
		},
		{
			description: "non-numeric minor version is rejected",
			input: mpsDevice{
				ComputeCapability: "7.invalid",
			},
			expectedIsAtLeastVolta:  false,
			expectedIsAtLeastAmpere: false,
			expectedMaxClients:      16,
		},
		{
			description: "pre-volta clients exceeded",
			input: mpsDevice{
				ComputeCapability: "6.1",
				Replicas:          29,
			},
			expectedIsAtLeastVolta:  false,
			expectedIsAtLeastAmpere: false,
			expectedMaxClients:      16,
			expectedAssertReplicas:  errInvalidDevice,
		},
		{
			description: "volta clients exceeded",
			input: mpsDevice{
				ComputeCapability: "7.0",
				Replicas:          49,
			},
			expectedIsAtLeastVolta:  true,
			expectedIsAtLeastAmpere: false,
			expectedMaxClients:      48,
			expectedAssertReplicas:  errInvalidDevice,
		},
		{
			description: "ampere clients exceeded",
			input: mpsDevice{
				ComputeCapability: "9.0",
				Replicas:          61,
			},
			expectedIsAtLeastVolta:  true,
			expectedIsAtLeastAmpere: true,
			expectedMaxClients:      60,
			expectedAssertReplicas:  errInvalidDevice,
		},
		{
			description: "pre-volta clients max",
			input: mpsDevice{
				ComputeCapability: "6.1",
				Replicas:          16,
			},
			expectedIsAtLeastVolta:  false,
			expectedIsAtLeastAmpere: false,
			expectedMaxClients:      16,
		},
		{
			description: "ampere clients max replicas",
			input: mpsDevice{
				ComputeCapability: "9.0",
				Replicas:          60,
			},
			expectedIsAtLeastVolta:  true,
			expectedIsAtLeastAmpere: true,
			expectedMaxClients:      60,
		},
	}

	for i := range testCases {
		tc := &testCases[i]
		t.Run(tc.description, func(t *testing.T) {
			require.Equal(t, tc.expectedIsAtLeastVolta, tc.input.isAtLeastVolta())
			require.Equal(t, tc.expectedIsAtLeastAmpere, tc.input.isAtLeastAmpere())
			require.Equal(t, tc.expectedMaxClients, tc.input.maxClients())
			require.ErrorIs(t, tc.input.assertReplicas(), tc.expectedAssertReplicas)
		})
	}
}
