package spec

import (
	"fmt"
	"testing"

	"github.com/burgrp/bleriot/lib/shared/firmware"
	"github.com/burgrp/bleriot/lib/shared/inventory"
	"github.com/burgrp/tinygo-drivers/onewire"
)

func sensorID(serial byte) DS18B20Sensor {
	id := DS18B20Sensor{0x28, serial}
	id[7] = onewire.CRC8(id[:7])
	return id
}

func TestRegisterContract(t *testing.T) {
	for _, test := range []struct {
		count   int
		enabled bool
	}{
		{0, false}, {1, false}, {MaxDS18B20Sensors, false},
		{0, true}, {1, true}, {MaxDS18B20Sensors, true},
	} {
		t.Run(fmt.Sprintf("%d-watchdog-%v", test.count, test.enabled), func(t *testing.T) {
			count := test.count
			config := Config{WatchdogEnabled: test.enabled, DS18B20Sensors: make([]DS18B20Sensor, count)}
			for index := range count {
				config.DS18B20Sensors[index] = sensorID(byte(index + 1))
			}
			deviceType := TypeForConfig(config)
			if err := deviceType.Validate(); err != nil {
				t.Fatal(err)
			}
			temperatureStart := 1
			if test.enabled {
				temperatureStart++
			}
			if len(deviceType.Registers) != temperatureStart+count {
				t.Fatalf("register count = %d, want %d", len(deviceType.Registers), temperatureStart+count)
			}
			relay := deviceType.Registers[0]
			if relay.Tag != 1 || relay.Name != "state" || relay.Type != inventory.TypeBool || relay.ReadOnly {
				t.Fatalf("incorrect relay contract: %#v", relay)
			}
			if test.enabled {
				watchdog := deviceType.Registers[1]
				if watchdog.Tag != 2 || watchdog.Name != "watchdog" || watchdog.Type != inventory.TypeInt || watchdog.ReadOnly {
					t.Fatalf("incorrect watchdog contract: %#v", watchdog)
				}
				if watchdog.Metadata["min"] != "0" || watchdog.Metadata["max"] != "60" || watchdog.Metadata["unit"] != "seconds" {
					t.Fatal("incorrect watchdog metadata")
				}
			} else {
				for _, register := range deviceType.Registers {
					if register.Tag == RegWatchdog || register.Name == "watchdog" {
						t.Fatal("disabled watchdog was still exported")
					}
				}
			}
			for index, register := range deviceType.Registers[temperatureStart:] {
				name := "temperature"
				if count > 1 {
					name += fmt.Sprintf(".%d", index+1)
				}
				if register.Tag != uint16(256+index) || register.Name != name || register.Type != inventory.TypeFloat || !register.ReadOnly {
					t.Fatalf("incorrect temperature contract: %#v", register)
				}
				if register.Conversion.Decode == nil || register.Conversion.Encode != nil ||
					register.Metadata["unit"] != "\u00b0C" || register.Metadata["id"] != fmt.Sprintf("%x", [8]byte(config.DS18B20Sensors[index])) {
					t.Fatal("incorrect temperature conversion or metadata")
				}
			}
			profile := deviceType.Firmware.TinyGo
			if deviceType.Chip.TinygoTarget != "py32f003x6" ||
				profile.Scheduler != firmware.SchedulerNone || profile.StackSizeBytes != 1024 ||
				profile.GarbageCollector != firmware.GCLeaking || profile.Serial != firmware.SerialRTT {
				t.Fatal("incorrect constrained-MCU build profile")
			}
		})
	}
}

func TestAutomaticTemperatureContract(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		deviceType := TypeForConfig(Config{WatchdogEnabled: enabled, DS18B20Sensors: []DS18B20Sensor{AnyDS18B20}})
		want := 2
		if enabled {
			want++
		}
		if len(deviceType.Registers) != want || deviceType.Registers[want-1].Metadata["id"] != "" {
			t.Fatal("incorrect automatic single-sensor register count or fixed ID")
		}
	}
}

func TestWatchdogIsDisabledByDefault(t *testing.T) {
	deviceType := TypeForConfig(Config{})
	if len(deviceType.Registers) != 1 || deviceType.Registers[0].Tag != RegRelay {
		t.Fatal("default configuration should export only relay state")
	}
}

func TestConfigValidation(t *testing.T) {
	valid := sensorID(1)
	wrongFamily := valid
	wrongFamily[0] = 0x10
	wrongFamily[7] = onewire.CRC8(wrongFamily[:7])
	badCRC := valid
	badCRC[7] ^= 1
	for _, test := range []struct {
		name    string
		sensors []DS18B20Sensor
		valid   bool
	}{
		{"none", nil, true},
		{"any single", []DS18B20Sensor{AnyDS18B20}, true},
		{"explicit single", []DS18B20Sensor{valid}, true},
		{"explicit multidrop", []DS18B20Sensor{valid, sensorID(2)}, true},
		{"too many", make([]DS18B20Sensor, MaxDS18B20Sensors+1), false},
		{"any in multidrop", []DS18B20Sensor{valid, AnyDS18B20}, false},
		{"two any", []DS18B20Sensor{AnyDS18B20, AnyDS18B20}, false},
		{"wrong family", []DS18B20Sensor{wrongFamily}, false},
		{"bad CRC", []DS18B20Sensor{badCRC}, false},
		{"duplicate", []DS18B20Sensor{valid, valid}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := (Config{DS18B20Sensors: test.sensors}).Validate()
			if (err == nil) != test.valid {
				t.Fatalf("validation = %v, valid = %v", err, test.valid)
			}
		})
	}
}

func TestTemperatureConversion(t *testing.T) {
	conversion := TypeForConfig(Config{DS18B20Sensors: []DS18B20Sensor{AnyDS18B20}}).Registers[1].Conversion
	for _, test := range []struct {
		raw  int32
		want float64
	}{
		{-880, -55},
		{-162, -10.125},
		{0, 0},
		{401, 25.0625},
		{2000, 125},
	} {
		value, err := conversion.Decode(test.raw)
		if err != nil || value != test.want {
			t.Errorf("decode(%d) = (%v, %v), want (%v, nil)", test.raw, value, err, test.want)
		}
	}
	for _, raw := range []int32{-881, 2001, 1<<31 - 1} {
		if value, err := conversion.Decode(raw); err == nil || value != nil {
			t.Errorf("invalid raw temperature %d = (%v, %v), want (nil, error)", raw, value, err)
		}
	}
}

func TestSampleIntervalNormalization(t *testing.T) {
	for _, test := range []struct {
		value, want uint32
	}{
		{0, 1000},
		{1, 800},
		{799, 800},
		{800, 800},
		{1000, 1000},
		{2000, 2000},
	} {
		config := Config{SampleIntervalMilliseconds: test.value, DS18B20Sensors: []DS18B20Sensor{AnyDS18B20}}.Normalized()
		if config.SampleIntervalMilliseconds != test.want {
			t.Fatalf("interval %d normalized to %d, want %d", test.value, config.SampleIntervalMilliseconds, test.want)
		}
	}
}

func TestInvalidSensorTagPanics(t *testing.T) {
	for _, index := range []int{-1, MaxDS18B20Sensors} {
		t.Run(fmt.Sprint(index), func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("invalid sensor index did not panic")
				}
			}()
			DS18B20RegisterTag(index)
		})
	}
}

func TestInvalidInventoryConfigPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("invalid inventory config did not panic")
		}
	}()
	TypeForConfig(Config{DS18B20Sensors: []DS18B20Sensor{AnyDS18B20, AnyDS18B20}})
}

func TestModeDefaultsToRelay(t *testing.T) {
	if (Config{}).Mode != ModeRelay {
		t.Fatal("the zero value of Mode must be ModeRelay for backward compatibility")
	}
}

func TestCelsiusToRaw(t *testing.T) {
	for _, test := range []struct {
		celsius int32
		want    int32
	}{
		{0, 0},
		{25, 400},
		{-55, -880},
		{125, 2000},
	} {
		if got := CelsiusToRaw(test.celsius); got != test.want {
			t.Errorf("CelsiusToRaw(%v) = %d, want %d", test.celsius, got, test.want)
		}
	}
}

func TestSetpointRegisterRange(t *testing.T) {
	config := Config{Mode: ModeThermostat, Hysteresis: 1, Setpoint: 25, DS18B20Sensors: []DS18B20Sensor{AnyDS18B20}}
	setpoint := TypeForConfig(config).Registers[1]
	if setpoint.Metadata["min"] != "-55" || setpoint.Metadata["max"] != "125" || setpoint.Metadata["unit"] != "\u00b0C" {
		t.Fatalf("incorrect setpoint metadata: %v", setpoint.Metadata)
	}
	for _, test := range []struct {
		celsius float64
		want    int32
	}{{25, 400}, {-55, -880}, {125, 2000}, {25.03, 400}} {
		if raw, err := setpoint.Conversion.Encode(test.celsius); err != nil || raw != test.want {
			t.Errorf("encode(%v) = (%d, %v), want (%d, nil)", test.celsius, raw, err, test.want)
		}
	}
	for _, celsius := range []float64{-55.1, 125.1, 200, -100, 1e12} {
		if raw, err := setpoint.Conversion.Encode(celsius); err == nil {
			t.Errorf("encode(%v) = %d, want an error", celsius, raw)
		}
	}
}

func TestThermostatModeRegisterContract(t *testing.T) {
	config := Config{
		Mode:           ModeThermostat,
		Heating:        true,
		Hysteresis:     1,
		Setpoint:       25,
		DS18B20Sensors: []DS18B20Sensor{sensorID(1)},
	}
	deviceType := TypeForConfig(config)
	if err := deviceType.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(deviceType.Registers) != 3 {
		t.Fatalf("register count = %d, want 3", len(deviceType.Registers))
	}
	state := deviceType.Registers[0]
	if state.Tag != RegRelay || state.Name != "state" || !state.ReadOnly {
		t.Fatalf("ModeThermostat must export a read-only state register: %#v", state)
	}
	setpoint := deviceType.Registers[1]
	if setpoint.Tag != RegSetpoint || setpoint.Name != "setpoint" || setpoint.Type != inventory.TypeFloat || setpoint.ReadOnly {
		t.Fatalf("incorrect setpoint contract: %#v", setpoint)
	}
	if setpoint.Conversion.Decode == nil || setpoint.Metadata["unit"] != "\u00b0C" {
		t.Fatal("incorrect setpoint conversion or metadata")
	}
	for _, register := range deviceType.Registers {
		if register.Tag == RegLimit || register.Name == "limit" {
			t.Fatal("ModeThermostat must not export a limit register")
		}
		if register.Tag == RegWatchdog {
			t.Fatal("ModeThermostat must not export a watchdog register")
		}
	}
}

func TestSafetySwitchModeRegisterContract(t *testing.T) {
	config := Config{
		Mode:           ModeSafetySwitch,
		Hysteresis:     1,
		SafetyLimit:    50,
		DS18B20Sensors: []DS18B20Sensor{sensorID(1)},
	}
	deviceType := TypeForConfig(config)
	if err := deviceType.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(deviceType.Registers) != 3 {
		t.Fatalf("register count = %d, want 3", len(deviceType.Registers))
	}
	limit := deviceType.Registers[1]
	if limit.Tag != RegLimit || limit.Name != "limit" || limit.Type != inventory.TypeFloat || !limit.ReadOnly {
		t.Fatalf("incorrect limit contract: %#v", limit)
	}
	if limit.Conversion.Decode == nil || limit.Conversion.Encode != nil || limit.Metadata["unit"] != "\u00b0C" {
		t.Fatal("incorrect limit conversion or metadata")
	}
	if value, err := limit.Conversion.Decode(CelsiusToRaw(config.SafetyLimit)); err != nil || value != float64(config.SafetyLimit) {
		t.Fatalf("limit decodes to (%v, %v), want %d", value, err, config.SafetyLimit)
	}
	state := deviceType.Registers[0]
	if state.Tag != RegRelay || state.Name != "alarm" || state.Type != inventory.TypeBool || !state.ReadOnly {
		t.Fatalf("ModeSafetySwitch must export a read-only alarm register: %#v", state)
	}
	for _, register := range deviceType.Registers {
		if register.Tag == RegSetpoint || register.Tag == RegWatchdog {
			t.Fatal("ModeSafetySwitch must not export a setpoint or watchdog register")
		}
	}
}

func TestModeValidation(t *testing.T) {
	sensor := []DS18B20Sensor{sensorID(1)}
	for _, test := range []struct {
		name   string
		config Config
		valid  bool
	}{
		{"relay default", Config{}, true},
		{"thermostat valid", Config{Mode: ModeThermostat, Hysteresis: 1, Setpoint: 25, DS18B20Sensors: sensor}, true},
		{"thermostat with watchdog", Config{Mode: ModeThermostat, WatchdogEnabled: true, Hysteresis: 1, Setpoint: 25, DS18B20Sensors: sensor}, false},
		{"thermostat without sensors", Config{Mode: ModeThermostat, Hysteresis: 1, Setpoint: 25}, false},
		{"thermostat with zero hysteresis", Config{Mode: ModeThermostat, Setpoint: 25, DS18B20Sensors: sensor}, false},
		{"thermostat with negative hysteresis", Config{Mode: ModeThermostat, Hysteresis: -1, Setpoint: 25, DS18B20Sensors: sensor}, false},
		{"thermostat with out-of-range setpoint", Config{Mode: ModeThermostat, Hysteresis: 1, Setpoint: 200, DS18B20Sensors: sensor}, false},
		{"safety switch valid", Config{Mode: ModeSafetySwitch, Hysteresis: 1, SafetyLimit: 50, DS18B20Sensors: sensor}, true},
		{"safety switch with watchdog", Config{Mode: ModeSafetySwitch, WatchdogEnabled: true, Hysteresis: 1, SafetyLimit: 50, DS18B20Sensors: sensor}, false},
		{"safety switch without sensors", Config{Mode: ModeSafetySwitch, Hysteresis: 1, SafetyLimit: 50}, false},
		{"safety switch with zero hysteresis", Config{Mode: ModeSafetySwitch, SafetyLimit: 50, DS18B20Sensors: sensor}, false},
		{"safety switch with out-of-range limit", Config{Mode: ModeSafetySwitch, Hysteresis: 1, SafetyLimit: -100, DS18B20Sensors: sensor}, false},
		{"unknown mode", Config{Mode: Mode(99)}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := test.config.Validate()
			if (err == nil) != test.valid {
				t.Fatalf("validation = %v, valid = %v", err, test.valid)
			}
		})
	}
}
