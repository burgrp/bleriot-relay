package relay

import (
	"time"

	"github.com/burgrp/bleriot-relay/fw/spec"
)

const nanosecondsPerSecond = int64(1_000_000_000)

type controlState struct {
	relay           int32
	mode            spec.Mode
	watchdogEnabled bool
	watchdog        watchdogLease
	heating         bool
	hysteresis      int32
	setpoint        int32
	safetyLimit     int32
	sensorFault     bool
}

// newControl converts the whole-degree Hysteresis, Setpoint, and SafetyLimit
// once to the DS18B20 raw format (Q12.4). The control loop then uses only
// integers (see hysteresisOutput).
func newControl(config spec.Config) controlState {
	// Tripping above the limit has the same polarity as heating: the output
	// is on below the threshold and turns off at or above it.
	heating := config.Heating
	if config.Mode == spec.ModeSafetySwitch {
		heating = !config.TripBelow
	}
	return controlState{
		mode:            config.Mode,
		watchdogEnabled: config.WatchdogEnabled,
		// The safety switch has no valid sample yet at power-up.
		sensorFault: config.Mode == spec.ModeSafetySwitch,
		heating:     heating,
		hysteresis:  spec.CelsiusToRaw(config.Hysteresis),
		setpoint:    spec.CelsiusToRaw(config.Setpoint),
		safetyLimit: spec.CelsiusToRaw(config.SafetyLimit),
	}
}

func (state *controlState) read(tag uint16, now int64) (int32, bool) {
	state.expireWatchdog(now)
	switch tag {
	case spec.RegRelay:
		if state.mode == spec.ModeSafetySwitch {
			// The alarm register is the inverse of the output.
			return 1 - state.relay, false
		}
		return state.relay, false
	case spec.RegWatchdog:
		if !state.watchdogEnabled {
			return 0, true
		}
		return state.watchdog.remaining(now), false
	case spec.RegSetpoint:
		if state.mode != spec.ModeThermostat {
			return 0, true
		}
		return state.setpoint, false
	case spec.RegLimit:
		if state.mode != spec.ModeSafetySwitch {
			return 0, true
		}
		return state.safetyLimit, false
	default:
		return 0, true
	}
}

func (state *controlState) write(tag uint16, value int32, null bool, now int64) {
	state.expireWatchdog(now)
	switch tag {
	case spec.RegWatchdog:
		if !state.watchdogEnabled {
			return
		}
		if !state.watchdog.set(value, null, now) {
			state.relay = 0
		}
	case spec.RegSetpoint:
		// A setpoint beyond the sensor range could keep the output on forever.
		if state.mode == spec.ModeThermostat && !null && spec.ValidTemperatureRaw(value) {
			state.setpoint = value
		}
	case spec.RegRelay:
		if state.mode != spec.ModeRelay || null || state.watchdogExpired(now) {
			return
		}
		state.relay = 0
		if value != 0 {
			state.relay = 1
		}
	}
}

// service applies the RF fail-safe. Only ModeRelay depends on RF: it turns the
// output off when RF is offline. ModeThermostat and ModeSafetySwitch run their
// control loop without RF (see evaluateThermostat and evaluateSafety), so
// online does not affect them.
func (state *controlState) service(online bool, now int64) {
	state.expireWatchdog(now)
	if state.mode == spec.ModeRelay && !online {
		state.relay = 0
	}
}

// evaluateThermostat sets the output of ModeThermostat from the sample of the
// first sensor. The two-point hysteresis band is centered on Setpoint: it
// spans Setpoint plus and minus half of Hysteresis. A missing or faulted
// sample sets sensorFault and turns the output off until the sensor recovers.
func (state *controlState) evaluateThermostat(sample int32, ready bool) {
	state.sensorFault = !ready
	if !ready {
		state.relay = 0
		return
	}
	half := state.hysteresis / 2
	state.relay = hysteresisOutput(state.relay, sample, state.setpoint-half, state.setpoint+half, state.heating)
}

// evaluateSafety sets the output of ModeSafetySwitch from every sensor
// (worst-of-N). A missing or faulted sensor sets sensorFault and turns the
// output off at once. Otherwise the worst sample controls the output: the
// highest with TripBelow false, the lowest with TripBelow true. The
// hysteresis band lies on the safe side of SafetyLimit. After a trip, every
// sensor must recover by the full Hysteresis. The first valid sample after
// power-up or a sensor fault ignores the band. It turns the output on when the
// worst sample is strictly on the safe side of the limit.
func (state *controlState) evaluateSafety(samples []int32, ready uint32, count uint8) {
	if count == 0 {
		state.sensorFault = true
		state.relay = 0
		return
	}
	var worst int32
	for index := uint8(0); index < count; index++ {
		if ready&(uint32(1)<<index) == 0 {
			state.sensorFault = true
			state.relay = 0
			return
		}
		sample := samples[index]
		if index == 0 || worseSample(sample, worst, state.heating) {
			worst = sample
		}
	}
	recovering := state.sensorFault
	state.sensorFault = false
	if recovering {
		// After power-up or a sensor fault there is no trip to recover from, so
		// the hysteresis band must not hold the output off: engage whenever the
		// worst sample is strictly on the safe side of the limit.
		if state.heating {
			state.relay = b2i(worst < state.safetyLimit)
		} else {
			state.relay = b2i(worst > state.safetyLimit)
		}
		return
	}
	// The band lies entirely on the safe side: the output trips at SafetyLimit
	// itself and re-engages only once the worst sample is Hysteresis beyond it.
	low, high := state.safetyLimit-state.hysteresis, state.safetyLimit
	if !state.heating {
		low, high = state.safetyLimit, state.safetyLimit+state.hysteresis
	}
	state.relay = hysteresisOutput(state.relay, worst, low, high, state.heating)
}

func b2i(value bool) int32 {
	if value {
		return 1
	}
	return 0
}

func worseSample(sample, worst int32, heating bool) bool {
	if heating {
		return sample > worst
	}
	return sample < worst
}

// hysteresisOutput returns the next relay command for sample relative to the
// dead band [low, high], holding the previous command while sample stays
// strictly inside it, to avoid chatter. heating selects ON-at-or-below-low and
// OFF-at-or-above-high polarity; clearing it inverts to ON-at-or-above-high
// and OFF-at-or-below-low.
func hysteresisOutput(previous, sample, low, high int32, heating bool) int32 {
	on, off := low, high
	if !heating {
		on, off = high, low
	}
	switch {
	case heating && sample <= on, !heating && sample >= on:
		return 1
	case heating && sample >= off, !heating && sample <= off:
		return 0
	default:
		return previous
	}
}

func (state *controlState) expireWatchdog(now int64) {
	if state.watchdogEnabled && state.watchdog.expire(now) {
		state.relay = 0
	}
}

func (state *controlState) watchdogExpired(now int64) bool {
	return state.watchdogEnabled && !state.watchdog.active(now)
}

type watchdogLease struct {
	deadline int64
}

func (lease *watchdogLease) set(value int32, null bool, now int64) bool {
	if null || value <= 0 {
		lease.deadline = 0
		return false
	}
	if value > spec.WatchdogMaxSeconds {
		value = spec.WatchdogMaxSeconds
	}
	lease.deadline = now + int64(value)*nanosecondsPerSecond
	return true
}

func (lease *watchdogLease) active(now int64) bool {
	return lease.deadline != 0 && now < lease.deadline
}

func (lease *watchdogLease) remaining(now int64) int32 {
	if !lease.active(now) {
		return 0
	}
	return int32((lease.deadline - now + nanosecondsPerSecond - 1) / nanosecondsPerSecond)
}

func (lease *watchdogLease) expire(now int64) bool {
	if lease.deadline == 0 || now < lease.deadline {
		return false
	}
	lease.deadline = 0
	return true
}

// offlineHeartbeat reproduces the RF node's 200 ms on/800 ms off LED
// heartbeat without a running node, so an LED that needs a blink cadence
// (ModeRelay's offline indication, or a sensor-fault blink in the autonomous
// modes) stays available even when the radio never started. The zero value
// starts "on", matching the node's own heartbeat phase.
type offlineHeartbeat struct {
	nextToggle int64
	on         bool
}

func (heartbeat *offlineHeartbeat) tick(now int64) bool {
	if heartbeat.nextToggle == 0 {
		heartbeat.on = true
		heartbeat.nextToggle = now + int64(200*time.Millisecond)
	}
	for now >= heartbeat.nextToggle {
		heartbeat.on = !heartbeat.on
		duration := int64(800 * time.Millisecond)
		if heartbeat.on {
			duration = int64(200 * time.Millisecond)
		}
		heartbeat.nextToggle += duration
	}
	return heartbeat.on
}

// thermostatLEDColor reports the controlled sensor's reading relative to
// Setpoint, steady with no heartbeat since ModeThermostat does not depend on
// RF connectivity: pure blue below the setpoint, pure red at or above it.
// This is independent of Heating, so the color always reflects the raw
// measurement-to-target comparison, not the relay command. A missing or
// faulted sensor blinks red (the same 200 ms on/800 ms off heartbeat as
// ModeRelay's offline indication) instead of a steady color, so the fault is
// visually distinct from a genuine over-setpoint reading.
func thermostatLEDColor(sample, setpoint int32, fault, pulse bool) int32 {
	if fault {
		if pulse {
			return 0xFF0000
		}
		return 0
	}
	if sample < setpoint {
		return 0x0000FF
	}
	return 0xFF0000
}

// safetyLEDColor reports the output command directly, steady with no
// heartbeat since ModeSafetySwitch does not depend on RF connectivity: green
// while engaged (safe), red while tripped off. A missing or faulted sensor
// blinks red instead of a steady color, so the fault is visually distinct
// from a genuine over-limit trip.
func safetyLEDColor(relayOn, fault, pulse bool) int32 {
	if fault {
		if pulse {
			return 0xFF0000
		}
		return 0
	}
	if relayOn {
		return 0x00FF10
	}
	return 0xFF0000
}

func statusLEDColor(online, pulse, watchdogExpired, relayOn bool) int32 {
	if !online {
		if pulse {
			return 0xFF3000
		}
		return 0
	}
	if watchdogExpired {
		if pulse {
			return 0x0000FF
		}
		return 0
	}
	if relayOn {
		return 0x00FF10
	}
	return 0xA05000
}
