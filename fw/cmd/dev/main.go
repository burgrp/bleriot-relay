//go:build !tinygo

package main

import (
	"time"

	"github.com/burgrp/bleriot-relay/fw/spec"
	"github.com/burgrp/bleriot/lib/shared/config"
	"github.com/burgrp/bleriot/lib/shared/inventory"
	"github.com/burgrp/bleriot/lib/site/cli"
)

var relayConfig = spec.Config{
	WatchdogEnabled: true,
	//DS18B20Sensors:  []spec.DS18B20Sensor{spec.AnyDS18B20},
}

var coolerConfig = spec.Config{
	Mode:           spec.ModeThermostat,
	Setpoint:       22,
	Hysteresis:     1,
	Heating:        false,
	DS18B20Sensors: []spec.DS18B20Sensor{spec.AnyDS18B20},
}

var heaterConfig = spec.Config{
	Mode:           spec.ModeThermostat,
	Setpoint:       22,
	Hysteresis:     1,
	Heating:        true,
	DS18B20Sensors: []spec.DS18B20Sensor{spec.AnyDS18B20},
}

var SafetySwitch = spec.Config{
	Mode:           spec.ModeSafetySwitch,
	SafetyLimit:    26,
	Hysteresis:     3,
	DS18B20Sensors: []spec.DS18B20Sensor{spec.AnyDS18B20},
}

var channel = inventory.Channel{
	Name:         "relay",
	Number:       37,
	SpreadFactor: config.SpreadFactorS8,
}

func main() {
	// This intentionally public bench identity is not deployment provisioning.
	cli.Start(inventory.Inventory{
		{
			Name:          "relay",
			Address:       [4]byte{0xA0, 0xA7, 0x2B, 0x86},
			Key:           [16]byte{0x92, 0x5F, 0x07, 0x01, 0xA2, 0xF7, 0x3F, 0x16, 0xF9, 0xAF, 0x3E, 0xCA, 0x00, 0xCA, 0x9C, 0xE4},
			Channel:       channel,
			OnlineTimeout: spec.OfflineTimeoutSeconds * time.Second,
			Type:          spec.TypeForConfig(relayConfig),
			Config:        relayConfig,
		},
		{
			Name:          "cooler",
			Address:       [4]byte{0x08, 0x4D, 0xDC, 0x29},
			Key:           [16]byte{0xE2, 0x49, 0xF3, 0x78, 0x22, 0x52, 0x3F, 0xD9, 0x58, 0xFF, 0xF6, 0xA8, 0xE1, 0xE4, 0x4C, 0x21},
			Channel:       channel,
			OnlineTimeout: spec.OfflineTimeoutSeconds * time.Second,
			Type:          spec.TypeForConfig(coolerConfig),
			Config:        coolerConfig,
		},
		{
			Name:          "heater",
			Address:       [4]byte{0xFE, 0xF2, 0xBC, 0x4F},
			Key:           [16]byte{0xBC, 0x2D, 0xA3, 0x6D, 0x45, 0xAC, 0xEF, 0x8D, 0xB1, 0xFB, 0x96, 0x18, 0xB8, 0x75, 0x1B, 0x0F},
			Channel:       channel,
			OnlineTimeout: spec.OfflineTimeoutSeconds * time.Second,
			Type:          spec.TypeForConfig(heaterConfig),
			Config:        heaterConfig,
		},
		{
			Name:          "safety",
			Address:       [4]byte{0x78, 0x96, 0xA6, 0xF9},
			Key:           [16]byte{0x09, 0x96, 0x12, 0xDA, 0x9C, 0x16, 0x02, 0x0A, 0xF0, 0xC1, 0x94, 0x2C, 0xD2, 0x2B, 0xE6, 0x87},
			Channel:       channel,
			OnlineTimeout: spec.OfflineTimeoutSeconds * time.Second,
			Type:          spec.TypeForConfig(SafetySwitch),
			Config:        SafetySwitch,
		},
	})
}
