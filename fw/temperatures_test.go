package relay

import (
	"testing"
	"time"

	"github.com/burgrp/bleriot-relay/fw/spec"
	"github.com/burgrp/tinygo-drivers/onewire"
	"github.com/burgrp/tinygo-drivers/onewire/ds18b20"
)

type fakeTemperatureNetwork struct {
	ids               [spec.MaxDS18B20Sensors]ds18b20.ROM
	samples           [spec.MaxDS18B20Sensors]int16
	configStatuses    [spec.MaxDS18B20Sensors]ds18b20.Status
	readStatuses      [spec.MaxDS18B20Sensors]ds18b20.Status
	powerStatus       ds18b20.Status
	startStatus       ds18b20.Status
	count             int
	configCalls       int
	readCalls         int
	singleConfigCalls int
	singleReadCalls   int
	powerCalls        int
	startCalls        int
	now               *int64
	startLatency      int64
	readLatency       int64
}

func (network *fakeTemperatureNetwork) index(rom ds18b20.ROM) int {
	for index := range network.count {
		if network.ids[index] == rom {
			return index
		}
	}
	panic("unexpected ROM in fake temperature network")
}

func (network *fakeTemperatureNetwork) Configure12Bit(rom ds18b20.ROM) ds18b20.Status {
	network.configCalls++
	return network.configStatuses[network.index(rom)]
}

func (network *fakeTemperatureNetwork) ConfigureSingle12Bit() ds18b20.Status {
	network.singleConfigCalls++
	return network.configStatuses[0]
}

func (network *fakeTemperatureNetwork) ReadSingleTemperatureRaw() (int16, ds18b20.Status) {
	network.singleReadCalls++
	*network.now += network.readLatency
	return network.samples[0], network.readStatuses[0]
}

func (network *fakeTemperatureNetwork) RequireExternalPowerAll() ds18b20.Status {
	network.powerCalls++
	return network.powerStatus
}

func (network *fakeTemperatureNetwork) StartConversionAll() ds18b20.Status {
	network.startCalls++
	*network.now += network.startLatency
	return network.startStatus
}

func (network *fakeTemperatureNetwork) ReadTemperatureRaw(rom ds18b20.ROM) (int16, ds18b20.Status) {
	network.readCalls++
	*network.now += network.readLatency
	index := network.index(rom)
	return network.samples[index], network.readStatuses[index]
}

func newTemperatures(config spec.Config) temperatureState {
	var state temperatureState
	state.init(config)
	return state
}

func temperatureFixture(count int, now *int64) (temperatureState, *fakeTemperatureNetwork) {
	config := spec.Config{DS18B20Sensors: make([]spec.DS18B20Sensor, count)}
	network := &fakeTemperatureNetwork{count: count, now: now}
	for index := range count {
		id := spec.DS18B20Sensor{0x28, byte(index + 1)}
		id[7] = onewire.CRC8(id[:7])
		config.DS18B20Sensors[index] = id
		network.ids[index] = ds18b20.ROM(id)
		network.samples[index] = int16(400 + index)
	}
	return newTemperatures(config), network
}

func startTemperatureConversion(t *testing.T, state *temperatureState, network *fakeTemperatureNetwork, clock func() int64) {
	t.Helper()
	for step := 0; step < int(state.count)+3; step++ {
		if _, status := state.service(network, clock); status != ds18b20.StatusOK {
			t.Fatalf("start conversion failed: %s", status)
		}
		if state.phase == temperatureWaitConversion {
			return
		}
	}
	t.Fatal("conversion did not start within the bounded number of passes")
}

func TestNoTemperatureRegistersDisablesBusOperations(t *testing.T) {
	now := int64(time.Second)
	state, network := temperatureFixture(0, &now)
	for range 10 {
		state.service(network, func() int64 { return now })
	}
	if network.configCalls != 0 || network.powerCalls != 0 || network.startCalls != 0 || network.readCalls != 0 {
		t.Fatal("disabled temperatures accessed the bus")
	}
	if value, null := state.read(spec.RegDS18B20Base); value != 0 || !null {
		t.Fatalf("disabled temperature = (%d, %v), want (0, true)", value, null)
	}
}

func TestConversionWaitAndAddressedReads(t *testing.T) {
	now := int64(time.Second)
	state, network := temperatureFixture(2, &now)
	network.startLatency = int64(2 * time.Millisecond)
	network.samples[0] = -162
	clock := func() int64 { return now }
	if _, null := state.read(spec.RegDS18B20Base); !null {
		t.Fatal("temperature must start NULL")
	}
	startTemperatureConversion(t, &state, network, clock)
	started := state.conversionStarted
	if network.configCalls != 2 || network.startCalls != 1 {
		t.Fatal("sensors were not configured before the single broadcast conversion")
	}
	if state.nextAction != now+int64(800*time.Millisecond) {
		t.Fatal("conversion wait must start after the broadcast completes")
	}
	now = state.nextAction - 1
	state.service(network, clock)
	if network.readCalls != 0 {
		t.Fatal("read a sensor before the full 800 ms conversion wait")
	}
	now++
	state.service(network, clock)
	for index := range 2 {
		before := network.readCalls
		state.service(network, clock)
		if network.readCalls != before+1 {
			t.Fatal("a pass must read exactly one addressed sensor")
		}
		if got, null := state.read(spec.DS18B20RegisterTag(index)); got != int32(network.samples[index]) || null {
			t.Fatalf("sensor %d = (%d, %v), want (%d, false)", index, got, null, network.samples[index])
		}
	}
	if _, null := state.read(spec.DS18B20RegisterTag(2)); !null {
		t.Fatal("unconfigured sensor tag did not return NULL")
	}
	state.service(network, clock)
	if state.nextAction != started+state.interval {
		t.Fatal("cycle was not scheduled from conversion start")
	}
	if state.phase != temperatureConfigure {
		t.Fatal("finished cycle did not return to configuration")
	}
}

func TestSensorFailureIsIsolatedAndRecovers(t *testing.T) {
	now := int64(time.Second)
	state, network := temperatureFixture(2, &now)
	clock := func() int64 { return now }
	startTemperatureConversion(t, &state, network, clock)
	now = state.nextAction
	state.service(network, clock)
	state.service(network, clock)
	network.readStatuses[1] = ds18b20.StatusScratchpadCRC
	if index, status := state.service(network, clock); index != 1 || status != ds18b20.StatusScratchpadCRC {
		t.Fatalf("sensor failure = (%d, %s), want (1, scratchpad CRC)", index, status)
	}
	if _, null := state.read(spec.RegDS18B20Base); null {
		t.Fatal("one failed sensor invalidated its successful neighbor")
	}
	if value, null := state.read(spec.RegDS18B20Base + 1); value != 0 || !null {
		t.Fatal("failed sensor retained a non-NULL sample")
	}
	state.service(network, clock)
	now = state.nextAction
	network.readStatuses[1] = ds18b20.StatusOK
	before := network.configCalls
	startTemperatureConversion(t, &state, network, clock)
	if network.configCalls != before+1 {
		t.Fatal("recovery should reconfigure only the failed sensor")
	}
	now = state.nextAction
	state.service(network, clock)
	state.service(network, clock)
	state.service(network, clock)
	if _, null := state.read(spec.RegDS18B20Base + 1); null {
		t.Fatal("recovered sensor remained NULL")
	}
}

func TestBusFailuresClearAllSamples(t *testing.T) {
	for _, status := range []ds18b20.Status{
		ds18b20.StatusNoPresence,
		ds18b20.StatusBusStuckLow,
	} {
		t.Run(status.String(), func(t *testing.T) {
			now := int64(time.Second)
			state, network := temperatureFixture(2, &now)
			clock := func() int64 { return now }
			startTemperatureConversion(t, &state, network, clock)
			now = state.nextAction
			state.service(network, clock)
			state.service(network, clock)
			network.readStatuses[1] = status
			if _, got := state.service(network, clock); got != status {
				t.Fatalf("bus error = %s, want %s", got, status)
			}
			if state.ready != 0 || state.configured != 0 || state.phase != temperatureConfigure {
				t.Fatal("unavailable bus did not clear all validity and configuration bits")
			}
		})
	}
}

func TestConfigurationFailures(t *testing.T) {
	t.Run("isolated sensor fault", func(t *testing.T) {
		now := int64(time.Second)
		state, network := temperatureFixture(2, &now)
		network.configStatuses[0] = ds18b20.StatusScratchpadCRC
		clock := func() int64 { return now }
		if index, status := state.service(network, clock); index != 0 || status != ds18b20.StatusScratchpadCRC {
			t.Fatalf("configuration error = (%d, %s)", index, status)
		}
		startTemperatureConversion(t, &state, network, clock)
		now = state.nextAction
		state.service(network, clock)
		state.service(network, clock)
		state.service(network, clock)
		if _, null := state.read(spec.RegDS18B20Base); !null {
			t.Fatal("failed configuration published a valid sample")
		}
		if _, null := state.read(spec.RegDS18B20Base + 1); null {
			t.Fatal("failed configuration invalidated another sensor")
		}
	})
	t.Run("unavailable bus", func(t *testing.T) {
		now := int64(time.Second)
		state, network := temperatureFixture(2, &now)
		state.ready = 3
		network.configStatuses[0] = ds18b20.StatusBusStuckLow
		if _, status := state.service(network, func() int64 { return now }); status != ds18b20.StatusBusStuckLow {
			t.Fatal("configuration bus fault was not reported")
		}
		if state.ready != 0 || state.configured != 0 || state.nextAction != now+state.interval {
			t.Fatal("configuration bus fault did not invalidate samples and schedule a retry")
		}
	})
	t.Run("no configured sensors", func(t *testing.T) {
		now := int64(time.Second)
		state, network := temperatureFixture(1, &now)
		network.configStatuses[0] = ds18b20.StatusConfiguration
		clock := func() int64 { return now }
		if _, status := state.service(network, clock); status != ds18b20.StatusConfiguration {
			t.Fatal("sensor configuration failure was not reported")
		}
		state.service(network, clock)
		state.service(network, clock)
		if network.startCalls != 0 || state.nextAction != now+state.interval {
			t.Fatal("empty configured bank attempted a conversion or failed to back off")
		}
	})
}

func TestPowerAndConversionFailuresAreReported(t *testing.T) {
	for _, test := range []struct {
		name         string
		power, start ds18b20.Status
		want         ds18b20.Status
	}{
		{"parasite power", ds18b20.StatusParasitePower, ds18b20.StatusOK, ds18b20.StatusParasitePower},
		{"conversion failure", ds18b20.StatusOK, ds18b20.StatusNoPresence, ds18b20.StatusNoPresence},
	} {
		t.Run(test.name, func(t *testing.T) {
			now := int64(time.Second)
			state, network := temperatureFixture(1, &now)
			network.powerStatus, network.startStatus = test.power, test.start
			state.ready = 1
			clock := func() int64 { return now }
			state.service(network, clock)
			state.service(network, clock)
			if index, status := state.service(network, clock); index != -1 || status != test.want {
				t.Fatalf("broadcast failure = (%d, %s), want (-1, %s)", index, status, test.want)
			}
			if state.ready != 0 || state.configured != 0 || state.nextAction != now+state.interval {
				t.Fatal("failed conversion retained valid data or did not schedule a retry")
			}
		})
	}
}

func TestTwentySensorsYieldBetweenReads(t *testing.T) {
	now := int64(time.Second)
	state, network := temperatureFixture(spec.MaxDS18B20Sensors, &now)
	network.readLatency = int64(11700 * time.Microsecond)
	clock := func() int64 { return now }
	startTemperatureConversion(t, &state, network, clock)
	started := state.conversionStarted
	now = state.nextAction
	state.service(network, clock)
	for index := range spec.MaxDS18B20Sensors {
		before := network.readCalls
		state.service(network, clock)
		if network.readCalls != before+1 {
			t.Fatalf("sensor pass %d did not yield after one addressed read", index)
		}
	}
	state.service(network, clock)
	if state.ready != (1<<spec.MaxDS18B20Sensors)-1 {
		t.Fatal("full sensor bank did not publish every temperature")
	}
	if now-started != int64(1034*time.Millisecond) || state.nextAction != now {
		t.Fatal("full bank should extend the cycle instead of catching up in a blocking batch")
	}
}

func TestWatchdogIsServicedDuringTemperatureConversion(t *testing.T) {
	control := newControl(spec.Config{WatchdogEnabled: true})
	control.write(spec.RegWatchdog, 1, false, 0)
	control.write(spec.RegRelay, 1, false, 0)
	now := int64(600 * time.Millisecond)
	state, network := temperatureFixture(1, &now)
	clock := func() int64 { return now }
	startTemperatureConversion(t, &state, network, clock)
	now = nanosecondsPerSecond
	control.service(true, now)
	state.service(network, clock)
	if control.relay != 0 || state.phase != temperatureWaitConversion || network.readCalls != 0 {
		t.Fatal("waiting for a conversion prevented watchdog expiry")
	}
}

func TestTemperatureServiceDoesNotAllocate(t *testing.T) {
	now := int64(time.Second)
	state, network := temperatureFixture(2, &now)
	clock := func() int64 { return now }
	if allocations := testing.AllocsPerRun(1000, func() {
		state.service(network, clock)
		now += int64(time.Second)
	}); allocations != 0 {
		t.Fatalf("steady-state temperature service allocated %v times", allocations)
	}
}

func TestAnyDS18B20UsesSkipROMAndSurvivesSensorReplacement(t *testing.T) {
	now := int64(time.Second)
	// An unconfigured ROM makes the fake panic if the addressed methods are used.
	network := &fakeTemperatureNetwork{count: 0, now: &now}
	network.samples[0] = 400
	state := newTemperatures(spec.Config{DS18B20Sensors: []spec.DS18B20Sensor{spec.AnyDS18B20}})
	clock := func() int64 { return now }
	if !state.single {
		t.Fatal("AnyDS18B20 must select the Skip ROM path")
	}

	runCycle := func() {
		t.Helper()
		for step := 0; step < 8; step++ {
			if _, status := state.service(network, clock); status != ds18b20.StatusOK {
				return
			}
			if state.phase == temperatureWaitConversion {
				now = state.nextAction
			}
			if state.phase == temperatureConfigure && state.index == 0 && state.conversionStarted == 0 && step > 0 {
				return
			}
		}
	}
	runCycle()
	if value, null := state.read(spec.RegDS18B20Base); null || value != 400 {
		t.Fatalf("AnyDS18B20 sample = (%d, %v), want (400, false)", value, null)
	}
	if network.singleConfigCalls != 1 || network.singleReadCalls != 1 {
		t.Fatal("AnyDS18B20 did not use the Skip ROM configuration and read")
	}

	// The sensor is unplugged: the sample becomes NULL.
	now = state.nextAction
	network.readStatuses[0] = ds18b20.StatusNoPresence
	runCycle()
	if _, null := state.read(spec.RegDS18B20Base); !null {
		t.Fatal("missing AnyDS18B20 sensor kept a stale sample")
	}

	// A different sensor is plugged in: it is configured again without any ID.
	now = state.nextAction
	network.readStatuses[0] = ds18b20.StatusOK
	network.samples[0] = 480
	configured := network.singleConfigCalls
	runCycle()
	now = state.nextAction
	runCycle()
	if network.singleConfigCalls == configured {
		t.Fatal("replacement sensor was not configured again")
	}
	if value, null := state.read(spec.RegDS18B20Base); null || value != 480 {
		t.Fatalf("replacement sample = (%d, %v), want (480, false)", value, null)
	}
}
