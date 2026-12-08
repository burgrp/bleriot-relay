package relay

import (
	"testing"

	"github.com/burgrp/bleriot-relay/fw/spec"
)

func TestWatchdogLease(t *testing.T) {
	const start = int64(12345)
	var lease watchdogLease
	if lease.remaining(start) != 0 || lease.active(start) {
		t.Fatal("watchdog must start expired")
	}
	if !lease.set(1000, false, start) {
		t.Fatal("positive write did not arm watchdog")
	}
	for _, test := range []struct {
		elapsed int64
		want    int32
	}{
		{0, 60},
		{1, 60},
		{nanosecondsPerSecond, 59},
		{59*nanosecondsPerSecond + 1, 1},
		{60*nanosecondsPerSecond - 1, 1},
		{60 * nanosecondsPerSecond, 0},
		{61 * nanosecondsPerSecond, 0},
	} {
		if got := lease.remaining(start + test.elapsed); got != test.want {
			t.Errorf("remaining after %d ns = %d, want %d", test.elapsed, got, test.want)
		}
	}
	if lease.expire(start + 60*nanosecondsPerSecond - 1) {
		t.Fatal("watchdog expired before deadline")
	}
	if !lease.expire(start+60*nanosecondsPerSecond) || lease.expire(start+61*nanosecondsPerSecond) {
		t.Fatal("watchdog should expire exactly once at deadline")
	}
}

func TestRelayWatchdogLifecycle(t *testing.T) {
	const start = int64(1000)
	state := newControl(spec.Config{WatchdogEnabled: true})
	state.write(spec.RegRelay, 1, false, start)
	if state.relay != 0 {
		t.Fatal("expired watchdog accepted relay write")
	}
	state.write(spec.RegWatchdog, 2, false, start)
	state.write(spec.RegRelay, 1, false, start)
	if value, null := state.read(spec.RegRelay, start); value != 1 || null {
		t.Fatalf("armed relay = (%d, %v), want (1, false)", value, null)
	}
	deadline := start + 2*nanosecondsPerSecond
	if value, null := state.read(spec.RegRelay, deadline); value != 0 || null {
		t.Fatalf("relay at deadline = (%d, %v), want (0, false)", value, null)
	}
	state.write(spec.RegRelay, 1, false, deadline)
	if state.relay != 0 {
		t.Fatal("relay write at deadline restored output")
	}
	state.write(spec.RegWatchdog, 5, false, deadline+1)
	if state.relay != 0 {
		t.Fatal("re-arming watchdog restored old relay state")
	}
	state.write(spec.RegRelay, 1, false, deadline+1)
	if state.relay != 1 {
		t.Fatal("fresh relay write after re-arming was ignored")
	}
}

func TestWatchdogRenewalAtExpiryClearsRelay(t *testing.T) {
	state := newControl(spec.Config{WatchdogEnabled: true})
	state.write(spec.RegWatchdog, 1, false, 0)
	state.write(spec.RegRelay, 1, false, 0)
	state.write(spec.RegWatchdog, 60, false, nanosecondsPerSecond)
	if state.relay != 0 || !state.watchdog.active(nanosecondsPerSecond) {
		t.Fatal("renewal at deadline must clear the old command before re-arming")
	}
}

func TestWatchdogExplicitExpiry(t *testing.T) {
	for _, test := range []struct {
		name  string
		value int32
		null  bool
	}{
		{name: "zero"},
		{name: "negative", value: -1},
		{name: "null", value: 60, null: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			state := newControl(spec.Config{WatchdogEnabled: true})
			state.write(spec.RegWatchdog, 60, false, 0)
			state.write(spec.RegRelay, 1, false, 0)
			state.write(spec.RegWatchdog, test.value, test.null, 1)
			if state.relay != 0 || state.watchdog.active(1) {
				t.Fatal("explicit watchdog expiry did not clear relay and lease")
			}
		})
	}
}

func TestRelayBooleanAndIgnoredWrites(t *testing.T) {
	state := newControl(spec.Config{WatchdogEnabled: true})
	state.write(spec.RegWatchdog, 60, false, 0)
	for _, value := range []int32{0, 1, 2, -1} {
		state.write(spec.RegRelay, value, false, 1)
		want := int32(0)
		if value != 0 {
			want = 1
		}
		if state.relay != want {
			t.Fatalf("boolean normalization of %d = %d, want %d", value, state.relay, want)
		}
	}
	state.write(spec.RegRelay, 0, true, 1)
	state.write(spec.RegDS18B20Base, 0, false, 1)
	state.write(999, 0, false, 1)
	if state.relay != 1 {
		t.Fatal("NULL, read-only, or unknown write changed relay")
	}
	if value, null := state.read(999, 1); value != 0 || !null {
		t.Fatalf("unknown read = (%d, %v), want (0, true)", value, null)
	}
	state.read(spec.RegDS18B20Base, 60*nanosecondsPerSecond)
	if state.relay != 0 {
		t.Fatal("temperature GET did not service watchdog expiry")
	}
}

func TestOfflineClearsRelayWithoutRestoringIt(t *testing.T) {
	state := newControl(spec.Config{WatchdogEnabled: true})
	state.write(spec.RegWatchdog, 60, false, 0)
	state.write(spec.RegRelay, 1, false, 0)
	state.service(false, spec.OfflineTimeoutSeconds*nanosecondsPerSecond)
	if state.relay != 0 || !state.watchdog.active(5*nanosecondsPerSecond) {
		t.Fatal("RF loss must clear the relay without changing an active lease")
	}
	state.service(true, 6*nanosecondsPerSecond)
	if state.relay != 0 {
		t.Fatal("reconnection restored old relay state")
	}
	state.write(spec.RegRelay, 1, false, 6*nanosecondsPerSecond)
	if state.relay != 1 {
		t.Fatal("fresh command with active lease did not restore relay")
	}
	state.service(true, 60*nanosecondsPerSecond)
	if state.relay != 0 {
		t.Fatal("watchdog expiry in service did not clear relay")
	}
}

func TestStatusLEDColor(t *testing.T) {
	for _, test := range []struct {
		name                       string
		online, pulse, expired, on bool
		want                       int32
	}{
		{"offline on", false, true, false, true, 0xFF3000},
		{"offline off", false, false, false, true, 0},
		{"offline priority", false, true, true, true, 0xFF3000},
		{"expired on", true, true, true, true, 0x0000FF},
		{"expired off", true, false, true, true, 0},
		{"relay off", true, true, false, false, 0xA05000},
		{"relay off without pulse", true, false, false, false, 0xA05000},
		{"relay on", true, true, false, true, 0x00FF10},
		{"relay on without pulse", true, false, false, true, 0x00FF10},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := statusLEDColor(test.online, test.pulse, test.expired, test.on); got != test.want {
				t.Fatalf("color = %#06x, want %#06x", got, test.want)
			}
		})
	}
}

func TestDisabledWatchdogAllowsRelayWithoutLease(t *testing.T) {
	state := newControl(spec.Config{})
	if state.watchdogEnabled || state.relay != 0 {
		t.Fatal("default configuration must disable watchdog and start with relay off")
	}
	state.write(spec.RegRelay, 1, false, 0)
	if value, null := state.read(spec.RegRelay, 0); value != 1 || null {
		t.Fatal("disabled watchdog still required a lease for the relay")
	}
	if value, null := state.read(spec.RegWatchdog, 0); value != 0 || !null {
		t.Fatal("disabled watchdog tag must return NULL")
	}
	for _, test := range []struct {
		value int32
		null  bool
	}{{60, false}, {0, false}, {-1, false}, {60, true}} {
		state.write(spec.RegWatchdog, test.value, test.null, 0)
		if state.relay != 1 || state.watchdog.deadline != 0 {
			t.Fatal("disabled watchdog accepted a lease or changed the relay")
		}
	}
	state.service(true, 120*nanosecondsPerSecond)
	if state.relay != 1 || state.watchdogExpired(120*nanosecondsPerSecond) {
		t.Fatal("disabled watchdog expired or stopped the relay")
	}
	if color := statusLEDColor(true, false, state.watchdogExpired(120*nanosecondsPerSecond), state.relay != 0); color != 0x00FF10 {
		t.Fatal("disabled watchdog did not use the steady relay LED indication")
	}
	state.write(spec.RegRelay, 0, false, 120*nanosecondsPerSecond)
	if color := statusLEDColor(true, true, state.watchdogExpired(120*nanosecondsPerSecond), state.relay != 0); color != 0xA05000 {
		t.Fatal("disabled watchdog showed expiry instead of idle amber")
	}
}

func TestDisabledWatchdogRetainsOfflineSafety(t *testing.T) {
	state := newControl(spec.Config{WatchdogEnabled: false})
	state.write(spec.RegRelay, 1, false, 0)
	state.service(false, spec.OfflineTimeoutSeconds*nanosecondsPerSecond)
	if state.relay != 0 {
		t.Fatal("disabling watchdog also disabled RF-loss safety")
	}
	if color := statusLEDColor(false, true, state.watchdogExpired(5*nanosecondsPerSecond), state.relay != 0); color != 0xFF3000 {
		t.Fatal("disabled watchdog did not retain the offline heartbeat")
	}
	state.service(true, 6*nanosecondsPerSecond)
	if state.relay != 0 {
		t.Fatal("reconnection restored an old relay command")
	}
	state.write(spec.RegRelay, 1, false, 6*nanosecondsPerSecond)
	if state.relay != 1 {
		t.Fatal("disabled watchdog did not accept a fresh command after reconnection")
	}
}

func TestControlDoesNotAllocate(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		state := newControl(spec.Config{WatchdogEnabled: enabled})
		state.write(spec.RegWatchdog, 60, false, 0)
		if allocations := testing.AllocsPerRun(1000, func() {
			state.write(spec.RegRelay, 1, false, 1)
			state.read(spec.RegRelay, 1)
			state.service(true, 1)
		}); allocations != 0 {
			t.Fatalf("steady-state control allocated %v times (watchdog enabled: %v)", allocations, enabled)
		}
	}
}

func TestHysteresisOutput(t *testing.T) {
	const low, high = int32(392), int32(408) // 25 °C centered, 1 °C wide band
	for _, test := range []struct {
		name     string
		heating  bool
		previous int32
		sample   int32
		want     int32
	}{
		{"heating below band engages", true, 0, 390, 1},
		{"heating at lower edge engages", true, 0, 392, 1},
		{"heating at upper edge disengages", true, 1, 408, 0},
		{"heating above band disengages", true, 1, 410, 0},
		{"heating inside band holds on", true, 1, 400, 1},
		{"heating inside band holds off", true, 0, 400, 0},
		{"cooling above band engages", false, 0, 410, 1},
		{"cooling below band disengages", false, 1, 390, 0},
		{"cooling inside band holds on", false, 1, 400, 1},
		{"cooling inside band holds off", false, 0, 400, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := hysteresisOutput(test.previous, test.sample, low, high, test.heating); got != test.want {
				t.Fatalf("hysteresisOutput = %d, want %d", got, test.want)
			}
		})
	}
}

func TestEvaluateThermostat(t *testing.T) {
	state := newControl(spec.Config{Mode: spec.ModeThermostat, Heating: true, Setpoint: 25, Hysteresis: 1})
	state.evaluateThermostat(390, true)
	if state.relay != 1 || state.sensorFault {
		t.Fatal("below setpoint did not engage heating")
	}
	state.evaluateThermostat(410, true)
	if state.relay != 0 || state.sensorFault {
		t.Fatal("above setpoint did not disengage heating")
	}
	state.relay = 1
	state.evaluateThermostat(0, false)
	if state.relay != 0 || !state.sensorFault {
		t.Fatal("a faulted sensor must force the output off and report sensorFault")
	}
}

func TestEvaluateSafetyWorstOfN(t *testing.T) {
	// Limit 25 °C (raw 400), hysteresis 1 °C (raw 16): trips at 400, re-engages at 384.
	state := newControl(spec.Config{Mode: spec.ModeSafetySwitch, SafetyLimit: 25, Hysteresis: 1})
	samples := []int32{300, 350}
	ready := uint32(0b11)
	state.evaluateSafety(samples, ready, 2)
	if state.relay != 1 || state.sensorFault {
		t.Fatal("all sensors safely below the limit did not engage the output")
	}
	samples[1] = 399
	state.evaluateSafety(samples, ready, 2)
	if state.relay != 1 {
		t.Fatal("a sensor just below the limit tripped the output")
	}
	samples[1] = 400
	state.evaluateSafety(samples, ready, 2)
	if state.relay != 0 || state.sensorFault {
		t.Fatal("one sensor at the limit did not trip the output")
	}
	samples[1] = 390
	state.evaluateSafety(samples, ready, 2)
	if state.relay != 0 {
		t.Fatal("recovery inside the hysteresis band restored the output too early")
	}
	samples[1] = 384
	state.evaluateSafety(samples, ready, 2)
	if state.relay != 1 {
		t.Fatal("all sensors a full hysteresis below the limit did not re-engage the output")
	}
	state.evaluateSafety(samples, 0b01, 2)
	if state.relay != 0 || !state.sensorFault {
		t.Fatal("a missing sensor must force the output off and report sensorFault, even with the rest in range")
	}
	state.evaluateSafety(nil, 0, 0)
	if state.relay != 0 || !state.sensorFault {
		t.Fatal("zero configured sensors must force the output off and report sensorFault")
	}
}

func TestEvaluateSafetyTripBelow(t *testing.T) {
	// Freeze protection: output stays on above 5 °C, trips at 5 °C, re-engages at 7 °C.
	state := newControl(spec.Config{Mode: spec.ModeSafetySwitch, TripBelow: true, SafetyLimit: 5, Hysteresis: 2})
	samples := []int32{200}
	state.evaluateSafety(samples, 1, 1)
	if state.relay != 1 {
		t.Fatal("sensor far above the limit did not engage the output")
	}
	samples[0] = 80
	state.evaluateSafety(samples, 1, 1)
	if state.relay != 0 {
		t.Fatal("sensor at the limit did not trip the cooling-direction output")
	}
	samples[0] = 100
	state.evaluateSafety(samples, 1, 1)
	if state.relay != 0 {
		t.Fatal("recovery inside the hysteresis band restored the output too early")
	}
	samples[0] = 112
	state.evaluateSafety(samples, 1, 1)
	if state.relay != 1 {
		t.Fatal("sensor a full hysteresis above the limit did not re-engage the output")
	}
}

func TestThermostatAndSafetySwitchIgnoreRFOffline(t *testing.T) {
	for _, mode := range []spec.Mode{spec.ModeThermostat, spec.ModeSafetySwitch} {
		state := newControl(spec.Config{Mode: mode})
		state.relay = 1
		state.service(false, 0)
		if state.relay != 1 {
			t.Fatalf("mode %v must not force the output off when RF is offline", mode)
		}
	}
}

func TestSetpointRegisterOnlyInThermostatMode(t *testing.T) {
	for _, mode := range []spec.Mode{spec.ModeRelay, spec.ModeSafetySwitch} {
		state := newControl(spec.Config{Mode: mode})
		state.write(spec.RegSetpoint, 500, false, 0)
		if _, null := state.read(spec.RegSetpoint, 0); !null {
			t.Fatalf("mode %v must not export a writable setpoint", mode)
		}
	}
	state := newControl(spec.Config{Mode: spec.ModeThermostat, Setpoint: 25})
	if value, null := state.read(spec.RegSetpoint, 0); value != 400 || null {
		t.Fatal("ModeThermostat did not report its initial setpoint")
	}
	state.write(spec.RegSetpoint, 450, false, 0)
	if value, _ := state.read(spec.RegSetpoint, 0); value != 450 {
		t.Fatal("ModeThermostat did not accept a setpoint write")
	}
	state.write(spec.RegSetpoint, 999, true, 0)
	if value, _ := state.read(spec.RegSetpoint, 0); value != 450 {
		t.Fatal("a NULL setpoint write must be ignored")
	}
}

func TestRelayRegisterReadOnlyOutsideModeRelay(t *testing.T) {
	for _, mode := range []spec.Mode{spec.ModeThermostat, spec.ModeSafetySwitch} {
		state := newControl(spec.Config{Mode: mode})
		state.relay = 1
		state.write(spec.RegRelay, 0, false, 0)
		if state.relay != 1 {
			t.Fatalf("mode %v must ignore manual relay writes", mode)
		}
	}
}

func TestThermostatLEDColor(t *testing.T) {
	for _, test := range []struct {
		name             string
		sample, setpoint int32
		fault, pulse     bool
		want             int32
	}{
		{"below setpoint", 390, 400, false, false, 0x0000FF},
		{"above setpoint", 410, 400, false, false, 0xFF0000},
		{"at setpoint", 400, 400, false, false, 0xFF0000},
		{"fault on", 0, 400, true, true, 0xFF0000},
		{"fault off", 0, 400, true, false, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := thermostatLEDColor(test.sample, test.setpoint, test.fault, test.pulse); got != test.want {
				t.Fatalf("thermostatLEDColor = %#06x, want %#06x", got, test.want)
			}
		})
	}
}

func TestSafetyLEDColor(t *testing.T) {
	for _, test := range []struct {
		name                  string
		relayOn, fault, pulse bool
		want                  int32
	}{
		{"engaged", true, false, false, 0x00FF10},
		{"tripped", false, false, false, 0xFF0000},
		{"fault on", true, true, true, 0xFF0000},
		{"fault off", true, true, false, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := safetyLEDColor(test.relayOn, test.fault, test.pulse); got != test.want {
				t.Fatalf("safetyLEDColor = %#06x, want %#06x", got, test.want)
			}
		})
	}
}

func TestOfflineHeartbeatCadence(t *testing.T) {
	var heartbeat offlineHeartbeat
	for _, test := range []struct {
		now  int64
		want bool
	}{
		{0, true},
		{int64(199 * nanosecondsPerSecond / 1000), true},
		{int64(200 * nanosecondsPerSecond / 1000), false},
		{int64(999 * nanosecondsPerSecond / 1000), false},
		{int64(1000 * nanosecondsPerSecond / 1000), true},
	} {
		if got := heartbeat.tick(test.now); got != test.want {
			t.Errorf("tick(%d) = %v, want %v", test.now, got, test.want)
		}
	}
}

func TestEvaluateControlDoesNotAllocate(t *testing.T) {
	thermostat := newControl(spec.Config{Mode: spec.ModeThermostat, Heating: true, Setpoint: 25, Hysteresis: 1})
	if allocations := testing.AllocsPerRun(1000, func() {
		thermostat.evaluateThermostat(390, true)
	}); allocations != 0 {
		t.Fatalf("steady-state thermostat evaluation allocated %v times", allocations)
	}

	safety := newControl(spec.Config{Mode: spec.ModeSafetySwitch, SafetyLimit: 25, Hysteresis: 1})
	samples := []int32{300, 350}
	if allocations := testing.AllocsPerRun(1000, func() {
		safety.evaluateSafety(samples, 0b11, 2)
	}); allocations != 0 {
		t.Fatalf("steady-state safety evaluation allocated %v times", allocations)
	}
}

func TestSafetySwitchAlarmRegisterIsInvertedOutput(t *testing.T) {
	state := newControl(spec.Config{Mode: spec.ModeSafetySwitch, SafetyLimit: 25, Hysteresis: 1})
	if value, null := state.read(spec.RegRelay, 0); value != 1 || null {
		t.Fatalf("alarm before the first valid sample = (%d, %v), want (1, false)", value, null)
	}
	samples := []int32{300}
	state.evaluateSafety(samples, 1, 1)
	if value, _ := state.read(spec.RegRelay, 0); value != 0 {
		t.Fatal("alarm must be false while the output is engaged")
	}
	samples[0] = 400
	state.evaluateSafety(samples, 1, 1)
	if value, _ := state.read(spec.RegRelay, 0); value != 1 {
		t.Fatal("alarm must become true when the limit trips the output")
	}
	samples[0] = 300
	state.evaluateSafety(samples, 1, 1)
	state.evaluateSafety(samples, 0, 1)
	if value, _ := state.read(spec.RegRelay, 0); value != 1 {
		t.Fatal("a faulted sensor must raise the alarm")
	}
	thermostat := newControl(spec.Config{Mode: spec.ModeThermostat})
	thermostat.relay = 1
	if value, _ := thermostat.read(spec.RegRelay, 0); value != 1 {
		t.Fatal("only the safety switch inverts the output register")
	}
}

func TestLimitRegisterOnlyInSafetyMode(t *testing.T) {
	for _, mode := range []spec.Mode{spec.ModeRelay, spec.ModeThermostat} {
		state := newControl(spec.Config{Mode: mode, SafetyLimit: 90})
		if _, null := state.read(spec.RegLimit, 0); !null {
			t.Fatalf("mode %v must not report a limit", mode)
		}
	}
	state := newControl(spec.Config{Mode: spec.ModeSafetySwitch, SafetyLimit: 90})
	if value, null := state.read(spec.RegLimit, 0); value != spec.CelsiusToRaw(90) || null {
		t.Fatalf("limit = (%d, %v), want (%d, false)", value, null, spec.CelsiusToRaw(90))
	}
	state.write(spec.RegLimit, 0, false, 0)
	if value, _ := state.read(spec.RegLimit, 0); value != spec.CelsiusToRaw(90) {
		t.Fatal("limit register must be read-only")
	}
}

func TestSafetySwitchEngagesInsideBandAfterPowerUpAndFault(t *testing.T) {
	// Limit 27 °C, hysteresis 5 °C: the band is 22..27 °C.
	state := newControl(spec.Config{Mode: spec.ModeSafetySwitch, SafetyLimit: 27, Hysteresis: 5})
	inBand := []int32{spec.CelsiusToRaw(25)}
	state.evaluateSafety(inBand, 1, 1)
	if state.relay != 1 {
		t.Fatal("power-up inside the band below the limit must engage the output")
	}
	state.evaluateSafety([]int32{spec.CelsiusToRaw(27)}, 1, 1)
	state.evaluateSafety(inBand, 1, 1)
	if state.relay != 0 {
		t.Fatal("after a real trip the band must hold the output off")
	}
	state.evaluateSafety(nil, 0, 1)
	state.evaluateSafety(inBand, 1, 1)
	if state.relay != 1 {
		t.Fatal("recovery from a sensor fault below the limit must engage the output")
	}
	state.evaluateSafety(nil, 0, 1)
	state.evaluateSafety([]int32{spec.CelsiusToRaw(28)}, 1, 1)
	if state.relay != 0 {
		t.Fatal("recovery from a sensor fault above the limit must stay off")
	}
	below := newControl(spec.Config{Mode: spec.ModeSafetySwitch, TripBelow: true, SafetyLimit: 5, Hysteresis: 2})
	below.evaluateSafety([]int32{spec.CelsiusToRaw(6)}, 1, 1)
	if below.relay != 1 {
		t.Fatal("TripBelow power-up inside the band above the limit must engage the output")
	}
}

func TestSetpointWriteIgnoresValuesOutsideSensorRange(t *testing.T) {
	state := newControl(spec.Config{Mode: spec.ModeThermostat, Setpoint: 25})
	for _, raw := range []int32{-880, 0, 2000} {
		state.write(spec.RegSetpoint, raw, false, 0)
		if value, _ := state.read(spec.RegSetpoint, 0); value != raw {
			t.Fatalf("setpoint write %d inside the sensor range was not accepted", raw)
		}
	}
	for _, raw := range []int32{-881, 2001, 1<<31 - 1, -1 << 31} {
		state.write(spec.RegSetpoint, raw, false, 0)
		if value, _ := state.read(spec.RegSetpoint, 0); value != 2000 {
			t.Fatalf("setpoint write %d outside the sensor range changed the setpoint to %d", raw, value)
		}
	}
}
