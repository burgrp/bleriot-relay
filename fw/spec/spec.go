package spec

import (
	"errors"

	"github.com/burgrp/tinygo-drivers/onewire/ds18b20"
)

// Mode selects the control behavior. The mode is fixed at build time and
// decides which registers TypeForConfig exports. The zero value, ModeRelay, is
// the original behavior, so a Config that does not set Mode keeps working.
type Mode uint8

const (
	// ModeRelay switches the output only on RF commands. It exports a
	// writable "state" register and an optional watchdog lease. The output
	// turns off when RF goes offline or the watchdog expires.
	ModeRelay Mode = iota

	// ModeThermostat controls the output without RF. A two-point hysteresis
	// loop keeps the first sensor in DS18B20Sensors near Setpoint. It exports
	// a read-only "state" register, which shows the output, and a writable
	// "setpoint" register. WatchdogEnabled must be false.
	ModeThermostat

	// ModeSafetySwitch protects a load without RF. The output turns off when
	// any sensor in DS18B20Sensors reaches SafetyLimit (worst-of-N). It
	// exports a read-only "alarm" register (tag RegRelay), which is true
	// while the output is off, and a read-only "limit" register (tag
	// RegLimit), which shows SafetyLimit. The alarm is also true when a
	// sensor is missing or faulted. WatchdogEnabled must be false.
	ModeSafetySwitch
)

// Config is the firmware configuration. TypeForConfig computes the registers
// from it, and the same value is baked into the firmware.
type Config struct {
	// Mode selects ModeRelay, ModeThermostat, or ModeSafetySwitch.
	Mode Mode

	// WatchdogEnabled turns on the watchdog lease of ModeRelay. Validate
	// rejects it in ModeThermostat and ModeSafetySwitch.
	WatchdogEnabled bool

	// Heating selects the polarity of ModeThermostat. True turns the output on
	// at or below the setpoint (heating). False turns it on at or above the
	// setpoint (cooling). Other modes ignore it.
	Heating bool

	// TripBelow selects the trip direction of ModeSafetySwitch. False, the
	// default, trips when a sensor reaches SafetyLimit or above
	// (overtemperature). True trips at SafetyLimit or below, for example for
	// freeze protection. Other modes ignore it.
	TripBelow bool

	// Hysteresis is the total width of the dead band, in whole degrees
	// Celsius. It prevents relay chatter. ModeThermostat and ModeSafetySwitch
	// require a value greater than zero. ModeRelay ignores it.
	//
	// ModeThermostat centers the band on Setpoint. With Heating true, the
	// output turns on at Setpoint - Hysteresis/2 or below and off at
	// Setpoint + Hysteresis/2 or above. Between these edges the output keeps
	// its state.
	//
	// ModeSafetySwitch puts the band on the safe side of SafetyLimit, so the
	// output never stays on past the limit. With TripBelow false, the output
	// turns off at SafetyLimit and on again at SafetyLimit - Hysteresis or
	// below.
	Hysteresis int32

	// Setpoint is the initial target temperature of ModeThermostat, in whole
	// degrees Celsius. The hub can change it through the "setpoint" register.
	// The firmware keeps a changed value in RAM only, and a reset restores
	// this value. Validate requires a value in the DS18B20 range. Other modes
	// ignore it.
	Setpoint int32

	// SafetyLimit is the trip temperature of ModeSafetySwitch, in whole
	// degrees Celsius. TripBelow selects the direction. The value is fixed in
	// the firmware, and the hub can only read it through the "limit"
	// register. Validate requires a value in the DS18B20 range. Other modes
	// ignore it.
	SafetyLimit int32

	// SampleIntervalMilliseconds is the length of one sampling cycle, from the
	// start of one conversion to the start of the next. It applies to all
	// modes when DS18B20Sensors is not empty. Zero selects
	// DefaultSampleIntervalMilliseconds. Normalized raises a smaller value to
	// MinimumSampleIntervalMilliseconds, which is the 12-bit conversion time.
	// A large sensor bank can make the cycle longer, but never shorter.
	SampleIntervalMilliseconds uint32

	// DS18B20Sensors lists the externally powered DS18B20 thermometers. Entry
	// i is temperature register i (tag RegDS18B20Base+i). The maximum is
	// MaxDS18B20Sensors. An empty list turns off temperatures and all 1-Wire
	// access. ModeRelay exports every entry as a read-only register.
	// ModeThermostat controls from entry 0 and exports the other entries for
	// monitoring. ModeSafetySwitch monitors every entry. ModeThermostat and
	// ModeSafetySwitch require at least one entry.
	DS18B20Sensors []DS18B20Sensor
}

// DS18B20Sensor is the 8-byte ROM address of one DS18B20, in the order that
// the firmware prints at boot over RTT. An address must have family code 0x28
// and a valid CRC, and it must be unique in DS18B20Sensors.
//
// The all-zero address, AnyDS18B20, means "any sensor". The firmware then sends
// commands without an address (1-Wire Skip ROM). A technician can replace the
// sensor while the device runs: the register is NULL until the new sensor
// answers, and then it recovers. The firmware does not read the ROM, so it does
// not check the family code. AnyDS18B20 must be the only entry. A second sensor
// on the bus usually corrupts the reads, so the register becomes NULL, but the
// CRC check cannot catch every corrupted read. Use explicit addresses for more
// than one sensor.
type DS18B20Sensor [8]byte

// AnyDS18B20 is the all-zero DS18B20Sensor sentinel that selects any sensor.
// Go cannot declare an array constant, so treat this variable as read-only.
var AnyDS18B20 DS18B20Sensor

// IsAny reports whether the sensor is the AnyDS18B20 sentinel.
func (sensor DS18B20Sensor) IsAny() bool {
	return sensor == AnyDS18B20
}

const (
	// RegRelay is the tag of the output register. It is "state" in ModeRelay
	// and ModeThermostat. In ModeSafetySwitch it is "alarm", the inverse of
	// the output.
	RegRelay uint16 = 1
	// RegWatchdog is the tag of the watchdog lease register of ModeRelay.
	RegWatchdog uint16 = 2
	// RegSetpoint is the tag of the writable "setpoint" register of
	// ModeThermostat.
	RegSetpoint uint16 = 3
	// RegLimit is the tag of the read-only "limit" register of
	// ModeSafetySwitch.
	RegLimit uint16 = 4
	// RegDS18B20Base is the tag of the first temperature register.
	RegDS18B20Base uint16 = 0x0100

	MaxDS18B20Sensors           = 20
	WatchdogMaxSeconds    int32 = 60
	OfflineTimeoutSeconds       = 5

	DefaultSampleIntervalMilliseconds = 1000
	MinimumSampleIntervalMilliseconds = 800

	// minimumCelsius and maximumCelsius are the measurement range of the
	// DS18B20. They come from its raw range, so they always match it.
	minimumCelsius = int32(ds18b20.MinimumTemperatureRaw) / ds18b20.RawUnitsPerDegree
	maximumCelsius = int32(ds18b20.MaximumTemperatureRaw) / ds18b20.RawUnitsPerDegree
)

func DS18B20RegisterTag(index int) uint16 {
	if index < 0 || index >= MaxDS18B20Sensors {
		panic("bleriot-relay: DS18B20 sensor index out of range")
	}
	return RegDS18B20Base + uint16(index)
}

// CelsiusToRaw converts a whole number of degrees Celsius to the DS18B20 raw
// format (Q12.4, 1/16 °C per unit). The wire format of the temperature
// registers is the same. This is an integer multiply, so it adds no
// soft-float code to firmware for this MCU, which has no FPU.
func CelsiusToRaw(celsius int32) int32 {
	return celsius * ds18b20.RawUnitsPerDegree
}

// ValidTemperatureRaw reports whether raw, in units of 1/16 °C, is inside the
// measurement range of the DS18B20.
func ValidTemperatureRaw(raw int32) bool {
	return raw >= int32(ds18b20.MinimumTemperatureRaw) && raw <= int32(ds18b20.MaximumTemperatureRaw)
}

func (config Config) Validate() error {
	if len(config.DS18B20Sensors) > MaxDS18B20Sensors {
		return errors.New("at most 20 DS18B20 sensors are supported")
	}
	for index, sensor := range config.DS18B20Sensors {
		if sensor.IsAny() {
			if len(config.DS18B20Sensors) != 1 {
				return errors.New("AnyDS18B20 requires exactly one DS18B20 sensor; multidrop needs explicit addresses")
			}
			continue
		}
		if status := ds18b20.ROM(sensor).Validate(); status != ds18b20.StatusOK {
			return errors.New(status.String())
		}
		for previous := range index {
			if config.DS18B20Sensors[previous] == sensor {
				return errors.New("DS18B20 sensor IDs must be unique")
			}
		}
	}
	switch config.Mode {
	case ModeRelay:
	case ModeThermostat, ModeSafetySwitch:
		if config.WatchdogEnabled {
			return errors.New("ModeThermostat and ModeSafetySwitch do not support a watchdog")
		}
		if len(config.DS18B20Sensors) == 0 {
			return errors.New("ModeThermostat and ModeSafetySwitch require at least one DS18B20 sensor")
		}
		if config.Hysteresis <= 0 {
			return errors.New("ModeThermostat and ModeSafetySwitch require a positive hysteresis")
		}
		limit := config.SafetyLimit
		if config.Mode == ModeThermostat {
			limit = config.Setpoint
		}
		if limit < minimumCelsius || limit > maximumCelsius {
			return errors.New("setpoint or safety limit is outside the DS18B20 temperature range")
		}
	default:
		return errors.New("unknown mode")
	}
	return nil
}

func (config Config) Normalized() Config {
	if config.SampleIntervalMilliseconds == 0 {
		config.SampleIntervalMilliseconds = DefaultSampleIntervalMilliseconds
	}
	if len(config.DS18B20Sensors) != 0 &&
		config.SampleIntervalMilliseconds < MinimumSampleIntervalMilliseconds {
		config.SampleIntervalMilliseconds = MinimumSampleIntervalMilliseconds
	}
	return config
}
