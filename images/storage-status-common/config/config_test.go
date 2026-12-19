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

package config_test

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/deckhouse/sds-common-lib/fs/fake"
	"github.com/deckhouse/sds-common-lib/monitoring"
	"github.com/deckhouse/storage-foundation/images/storage-status-common/config"
)

func TestControllerNamespace(t *testing.T) {
	t.Setenv(config.NodeName, "test-node")
	t.Setenv(config.MachineID, "test-id")
	fakeFS, err := fake.NewBuilder("/").Build()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ env, want string }{
		{"", "d8-storage-foundation"},
		{"custom-namespace", "custom-namespace"},
	} {
		t.Setenv(config.ControllerNamespace, tc.env)
		cfg, err := config.NewConfig(fakeFS)
		if assert.NoError(t, err) {
			assert.Equal(t, tc.want, cfg.ControllerNamespace)
		}
	}
}

func TestMetricsBindAddress(t *testing.T) {
	t.Setenv(config.NodeName, "test-node")
	t.Setenv(config.MachineID, "test-id")
	fakeFS, err := fake.NewBuilder("/").Build()
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, address, legacyAddress, want string
	}{
		{name: "default", want: ":4202"},
		{name: "legacy", legacyAddress: "127.0.0.1:4216", want: "127.0.0.1:4216"},
		{name: "standard", address: "0.0.0.0:4216", want: "0.0.0.0:4216"},
		{name: "standard takes precedence", address: "127.0.0.1:4216", legacyAddress: "0.0.0.0:4216", want: "127.0.0.1:4216"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(monitoring.EnvMetricsBindAddress, tc.address)
			t.Setenv(config.MetricsPort, tc.legacyAddress)
			cfg, err := config.NewConfig(fakeFS)
			if assert.NoError(t, err) {
				assert.Equal(t, tc.want, cfg.MetricsPort)
			}
		})
	}
}

func TestNewConfig(t *testing.T) {
	t.Run("AllValuesSet_ReturnsNoError", func(t *testing.T) {
		expNodeName := "test-node"
		expMetricsPort := ":0000"
		expMachineID := "test-id"

		err := os.Setenv(config.NodeName, expNodeName)
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.MetricsPort, expMetricsPort)
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.MachineID, expMachineID)
		if err != nil {
			t.Error(err)
		}
		defer os.Clearenv()

		fakeFS, err := fake.NewBuilder("/").Build()
		if err != nil {
			t.Error(err)
		}
		opts, err := config.NewConfig(fakeFS)

		if assert.NoError(t, err) {
			assert.Equal(t, expNodeName, opts.NodeName)
			assert.Equal(t, expMetricsPort, opts.MetricsPort)
			assert.Equal(t, expMachineID, opts.MachineID)
		}
	})

	t.Run("NodeNameNotSet_ReturnsError", func(t *testing.T) {
		expMetricsPort := ":0000"
		expErrorMsg := fmt.Sprintf("[NewConfig] required %s env variable is not specified", config.NodeName)

		err := os.Setenv(config.MetricsPort, expMetricsPort)
		if err != nil {
			t.Error(err)
		}
		defer os.Clearenv()

		fakeFS, err := fake.NewBuilder("/").Build()
		if err != nil {
			t.Error(err)
		}
		_, err = config.NewConfig(fakeFS)
		assert.EqualError(t, err, expErrorMsg)
	})

	t.Run("MachineIDNotSet_ReadsFromFile", func(t *testing.T) {
		expMetricsPort := ":0000"
		expNodeName := "test-node"
		expMachineID := "test-machine-id-from-file"

		err := os.Setenv(config.MetricsPort, expMetricsPort)
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.NodeName, expNodeName)
		if err != nil {
			t.Error(err)
		}
		defer os.Clearenv()

		fakeFS, err := fake.NewBuilder("/").
			WithFileAtPath("etc/machine-id", fake.RWContentFromString(expMachineID)).
			Build()
		if err != nil {
			t.Error(err)
		}

		opts, err := config.NewConfig(fakeFS)

		if assert.NoError(t, err) {
			assert.Equal(t, expNodeName, opts.NodeName)
			assert.Equal(t, expMetricsPort, opts.MetricsPort)
			assert.Equal(t, expMachineID, opts.MachineID)
		}
	})

	t.Run("MetricsPortNotSet_ReturnsDefaultPort", func(t *testing.T) {
		expNodeName := "test-node"
		expMetricsPort := ":4202"
		expMachineID := "test-id"

		err := os.Setenv(config.NodeName, expNodeName)
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.MachineID, expMachineID)
		if err != nil {
			t.Error(err)
		}

		defer os.Clearenv()

		fakeFS, err := fake.NewBuilder("/").Build()
		if err != nil {
			t.Error(err)
		}
		opts, err := config.NewConfig(fakeFS)

		if assert.NoError(t, err) {
			assert.Equal(t, expNodeName, opts.NodeName)
			assert.Equal(t, expMetricsPort, opts.MetricsPort)
			assert.Equal(t, expMachineID, opts.MachineID)
		}
	})

	t.Run("MachineIDFileReadError_ReturnsError", func(t *testing.T) {
		expMetricsPort := ":0000"
		expNodeName := "test-node"
		expErrorMsg := "failed to read machine ID from /etc/machine-id"

		err := os.Setenv(config.MetricsPort, expMetricsPort)
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.NodeName, expNodeName)
		if err != nil {
			t.Error(err)
		}
		defer os.Clearenv()

		// Don't create the file - this will cause a "file not found" error
		fakeFS, err := fake.NewBuilder("/").Build()
		if err != nil {
			t.Error(err)
		}

		_, err = config.NewConfig(fakeFS)
		assert.Contains(t, err.Error(), expErrorMsg)
	})

	t.Run("ProbeFieldsNotSet_ReturnsDefaults", func(t *testing.T) {
		err := os.Setenv(config.NodeName, "test-node")
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.MachineID, "test-id")
		if err != nil {
			t.Error(err)
		}
		defer os.Clearenv()

		fakeFS, err := fake.NewBuilder("/").Build()
		if err != nil {
			t.Error(err)
		}
		opts, err := config.NewConfig(fakeFS)

		if assert.NoError(t, err) {
			assert.Equal(t, 10*time.Minute, opts.ProbeInterval)
			assert.Equal(t, 2*time.Minute, opts.MaxProbeDuration)
			assert.Empty(t, opts.ProbeImage)
			assert.Equal(t, 10*time.Second, opts.ComponentPollInterval)
			assert.False(t, opts.ActiveProbesEnabled)
			assert.Equal(t, 85, opts.SpaceWarningPercent)
			assert.Equal(t, 95, opts.SpaceCriticalPercent)
		}
	})

	t.Run("ProbeFieldsSet_ReturnsParsedValues", func(t *testing.T) {
		expProbeImage := "registry.example.com/probe:latest"

		err := os.Setenv(config.NodeName, "test-node")
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.MachineID, "test-id")
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.ProbeInterval, "60")
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.MaxProbeDuration, "30")
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.ProbeImage, expProbeImage)
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.ComponentPollInterval, "5")
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.ActiveProbesEnabled, "true")
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.SpaceWarningPercent, "80")
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.SpaceCriticalPercent, "90")
		if err != nil {
			t.Error(err)
		}
		defer os.Clearenv()

		fakeFS, err := fake.NewBuilder("/").Build()
		if err != nil {
			t.Error(err)
		}
		opts, err := config.NewConfig(fakeFS)

		if assert.NoError(t, err) {
			assert.Equal(t, 60*time.Second, opts.ProbeInterval)
			assert.Equal(t, 30*time.Second, opts.MaxProbeDuration)
			assert.Equal(t, expProbeImage, opts.ProbeImage)
			assert.Equal(t, 5*time.Second, opts.ComponentPollInterval)
			assert.True(t, opts.ActiveProbesEnabled)
			assert.Equal(t, 80, opts.SpaceWarningPercent)
			assert.Equal(t, 90, opts.SpaceCriticalPercent)
		}
	})

	t.Run("ProbeIntervalInvalid_ReturnsError", func(t *testing.T) {
		expErrorMsg := fmt.Sprintf("[NewConfig] unable to get %s", config.ProbeInterval)

		err := os.Setenv(config.NodeName, "test-node")
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.MachineID, "test-id")
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.ProbeInterval, "not-a-number")
		if err != nil {
			t.Error(err)
		}
		defer os.Clearenv()

		fakeFS, err := fake.NewBuilder("/").Build()
		if err != nil {
			t.Error(err)
		}
		_, err = config.NewConfig(fakeFS)
		assert.Contains(t, err.Error(), expErrorMsg)
	})

	t.Run("MaxProbeDurationInvalid_ReturnsError", func(t *testing.T) {
		expErrorMsg := fmt.Sprintf("[NewConfig] unable to get %s", config.MaxProbeDuration)

		err := os.Setenv(config.NodeName, "test-node")
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.MachineID, "test-id")
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.MaxProbeDuration, "not-a-number")
		if err != nil {
			t.Error(err)
		}
		defer os.Clearenv()

		fakeFS, err := fake.NewBuilder("/").Build()
		if err != nil {
			t.Error(err)
		}
		_, err = config.NewConfig(fakeFS)
		assert.Contains(t, err.Error(), expErrorMsg)
	})

	t.Run("ComponentPollIntervalInvalid_ReturnsError", func(t *testing.T) {
		expErrorMsg := fmt.Sprintf("[NewConfig] unable to get %s", config.ComponentPollInterval)

		err := os.Setenv(config.NodeName, "test-node")
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.MachineID, "test-id")
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.ComponentPollInterval, "not-a-number")
		if err != nil {
			t.Error(err)
		}
		defer os.Clearenv()

		fakeFS, err := fake.NewBuilder("/").Build()
		if err != nil {
			t.Error(err)
		}
		_, err = config.NewConfig(fakeFS)
		assert.Contains(t, err.Error(), expErrorMsg)
	})

	t.Run("ActiveProbesEnabledInvalid_ReturnsError", func(t *testing.T) {
		expErrorMsg := fmt.Sprintf("[NewConfig] unable to get %s", config.ActiveProbesEnabled)

		err := os.Setenv(config.NodeName, "test-node")
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.MachineID, "test-id")
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.ActiveProbesEnabled, "not-a-bool")
		if err != nil {
			t.Error(err)
		}
		defer os.Clearenv()

		fakeFS, err := fake.NewBuilder("/").Build()
		if err != nil {
			t.Error(err)
		}
		_, err = config.NewConfig(fakeFS)
		assert.Contains(t, err.Error(), expErrorMsg)
	})

	t.Run("SpaceWarningPercentInvalid_ReturnsError", func(t *testing.T) {
		expErrorMsg := fmt.Sprintf("[NewConfig] unable to get %s", config.SpaceWarningPercent)

		err := os.Setenv(config.NodeName, "test-node")
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.MachineID, "test-id")
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.SpaceWarningPercent, "not-a-number")
		if err != nil {
			t.Error(err)
		}
		defer os.Clearenv()

		fakeFS, err := fake.NewBuilder("/").Build()
		if err != nil {
			t.Error(err)
		}
		_, err = config.NewConfig(fakeFS)
		assert.Contains(t, err.Error(), expErrorMsg)
	})

	t.Run("SpaceCriticalPercentInvalid_ReturnsError", func(t *testing.T) {
		expErrorMsg := fmt.Sprintf("[NewConfig] unable to get %s", config.SpaceCriticalPercent)

		err := os.Setenv(config.NodeName, "test-node")
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.MachineID, "test-id")
		if err != nil {
			t.Error(err)
		}
		err = os.Setenv(config.SpaceCriticalPercent, "not-a-number")
		if err != nil {
			t.Error(err)
		}
		defer os.Clearenv()

		fakeFS, err := fake.NewBuilder("/").Build()
		if err != nil {
			t.Error(err)
		}
		_, err = config.NewConfig(fakeFS)
		assert.Contains(t, err.Error(), expErrorMsg)
	})
}
