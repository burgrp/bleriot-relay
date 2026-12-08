//go:build tinygo

package relay

import (
	"image/color"
	"machine"
	"time"

	"github.com/burgrp/bleriot-relay/fw/spec"
	"github.com/burgrp/bleriot/lib/node"
	"github.com/burgrp/bleriot/lib/node/pan211x"
	"github.com/burgrp/tinygo-drivers/onewire"
	"github.com/burgrp/tinygo-drivers/onewire/ds18b20"
	"github.com/burgrp/tinygo-drivers/ws2812"
)

const (
	pinRelay     = machine.PB1
	pinStatusLED = machine.PB0
	pinSensor    = machine.PA0
	pinRadioSCK  = machine.PA2
	pinRadioData = machine.PA1
	pinRadioCS   = machine.PA4
)

var (
	oneWireHardware py32OneWireHardware
	oneWireBus      = onewire.NewMaster(&oneWireHardware)
	temperatureBus  = temperatureAccess{
		Network: ds18b20.NewNetwork(&oneWireBus),
		bus:     &oneWireBus,
	}
)

// temperatureAccess adds Skip ROM access for the spec.AnyDS18B20 sentinel to
// the addressed multidrop driver. Both share one 1-Wire bus. The Skip ROM
// code reuses the bus and CRC routines the multidrop driver already links,
// because the driver's single-drop Device would add about 1.2 KB of flash.
type temperatureAccess struct {
	ds18b20.Network
	bus onewire.Bus
}

const (
	commandSkipROM         = 0xcc
	commandReadScratchpad  = 0xbe
	commandWriteScratchpad = 0x4e
	configuration12Bit     = 0x7f
	scratchpadSize         = 9
)

// ConfigureSingle12Bit selects volatile 12-bit resolution of the only sensor.
func (access *temperatureAccess) ConfigureSingle12Bit() ds18b20.Status {
	scratchpad, status := access.readSingleScratchpad()
	if status != ds18b20.StatusOK || scratchpad[4]&0x60 == 0x60 {
		return status
	}
	if status := access.startSingleCommand(commandWriteScratchpad); status != ds18b20.StatusOK {
		return status
	}
	access.bus.SendByte(scratchpad[2])
	access.bus.SendByte(scratchpad[3])
	access.bus.SendByte(configuration12Bit)
	scratchpad, status = access.readSingleScratchpad()
	if status == ds18b20.StatusOK && scratchpad[4]&0x60 != 0x60 {
		return ds18b20.StatusConfiguration
	}
	return status
}

// ReadSingleTemperatureRaw reads the only sensor in units of 1/16 degree.
func (access *temperatureAccess) ReadSingleTemperatureRaw() (int16, ds18b20.Status) {
	scratchpad, status := access.readSingleScratchpad()
	if status != ds18b20.StatusOK {
		return 0, status
	}
	raw := int16(uint16(scratchpad[0]) | uint16(scratchpad[1])<<8)
	if raw < ds18b20.MinimumTemperatureRaw || raw > ds18b20.MaximumTemperatureRaw {
		return 0, ds18b20.StatusTemperatureRange
	}
	return raw, ds18b20.StatusOK
}

func (access *temperatureAccess) startSingleCommand(command byte) ds18b20.Status {
	switch access.bus.Reset() {
	case onewire.ResetPresent:
	case onewire.ResetNoPresence:
		return ds18b20.StatusNoPresence
	default:
		return ds18b20.StatusBusStuckLow
	}
	access.bus.SendByte(commandSkipROM)
	access.bus.SendByte(command)
	return ds18b20.StatusOK
}

func (access *temperatureAccess) readSingleScratchpad() ([scratchpadSize]byte, ds18b20.Status) {
	var scratchpad [scratchpadSize]byte
	if status := access.startSingleCommand(commandReadScratchpad); status != ds18b20.StatusOK {
		return scratchpad, status
	}
	allZero := true
	for index := range scratchpad {
		scratchpad[index] = access.bus.ReceiveByte()
		allZero = allZero && scratchpad[index] == 0
	}
	if allZero {
		return scratchpad, ds18b20.StatusInvalidScratchpad
	}
	if onewire.CRC8(scratchpad[:scratchpadSize-1]) != scratchpad[scratchpadSize-1] {
		return scratchpad, ds18b20.StatusScratchpadCRC
	}
	return scratchpad, ds18b20.StatusOK
}

type Device struct {
	control        controlState
	temperatures   temperatureState
	searcher       onewire.Searcher
	led            ws2812.Device
	ledColors      [1]color.RGBA
	ledRGB         int32
	ledInitialized bool
}

// Run starts the relay firmware with baked provisioning and configuration.
func Run(provisioning node.Provisioning, config spec.Config) {
	device := newDevice(config)
	if err := config.Validate(); err != nil {
		halt(device, "invalid relay configuration: "+err.Error())
		return
	}
	if err := device.writeLED(0); err != nil {
		halt(device, "failed to start status LED: "+err.Error())
		return
	}
	device.temperatures.init(config)
	if device.temperatures.count != 0 {
		initOneWire()
		device.listTemperatures()
	}

	if provisioning.OnlineTimeout == 0 {
		provisioning.OnlineTimeout = spec.OfflineTimeoutSeconds * time.Second
	}
	// ModeThermostat and ModeSafetySwitch must keep controlling the output
	// from temperature alone even if the radio never comes up, so a failed
	// start no longer ends the firmware in a relay-only offline loop; it
	// falls through to the same loop below with bleNode left nil.
	bleNode, err := pan211x.StartNode(provisioning, pinRadioSCK, pinRadioData, pinRadioCS, device)
	if err != nil {
		println("failed to start BleRiot node: " + err.Error())
	}

	var heartbeat offlineHeartbeat
	for {
		now := monotonicNanoseconds()
		device.control.expireWatchdog(now)
		device.applyRelay()

		index, status := device.temperatures.service(&temperatureBus, monotonicNanoseconds)
		if status != ds18b20.StatusOK {
			if index >= 0 {
				println("DS18B20 sensor", index+1, ":", status.String())
			} else {
				println("DS18B20 bus:", status.String())
			}
		}
		device.evaluateControl()

		var online, pulse bool
		if bleNode != nil {
			online, pulse, _ = bleNode.PollWithStatus()
		} else {
			pulse = heartbeat.tick(monotonicNanoseconds())
		}
		if err := device.syncStatus(online, pulse); err != nil {
			halt(device, "failed to update status LED: "+err.Error())
			return
		}
	}
}

func newDevice(config spec.Config) *Device {
	// Preload high before enabling the active-low optotriac output.
	pinRelay.Configure(machine.PinConfig{Mode: machine.PinInputPullup})
	pinRelay.High()
	pinRelay.Configure(machine.PinConfig{Mode: machine.PinOutput})

	pinStatusLED.Configure(machine.PinConfig{Mode: machine.PinInputPulldown})
	pinStatusLED.Low()
	pinStatusLED.Configure(machine.PinConfig{Mode: machine.PinOutput})
	device := &Device{
		control: newControl(config),
		led:     ws2812.NewWS2812(pinStatusLED),
	}
	device.led.SetBrightness(128)
	return device
}

func (device *Device) Read(tag uint16) (int32, bool) {
	value, null := device.control.read(tag, monotonicNanoseconds())
	device.applyRelay()
	if tag == spec.RegRelay || tag == spec.RegWatchdog || tag == spec.RegSetpoint || tag == spec.RegLimit {
		return value, null
	}
	return device.temperatures.read(tag)
}

func (device *Device) Write(tag uint16, value int32, null bool) {
	device.control.write(tag, value, null, monotonicNanoseconds())
	device.applyRelay()
}

func (device *Device) applyRelay() {
	pinRelay.Set(device.control.relay == 0)
}

// evaluateControl recomputes the relay command for the autonomous modes
// from the current temperature samples. ModeRelay's command comes solely
// from register writes and RF status (controlState.write/service), so this
// is a no-op there.
func (device *Device) evaluateControl() {
	switch device.control.mode {
	case spec.ModeThermostat:
		device.control.evaluateThermostat(device.temperatures.samples[0], device.temperatures.ready&1 != 0)
	case spec.ModeSafetySwitch:
		count := device.temperatures.count
		device.control.evaluateSafety(device.temperatures.samples[:count], device.temperatures.ready, count)
	}
}

func (device *Device) syncStatus(online, pulse bool) error {
	now := monotonicNanoseconds()
	device.control.service(online, now)
	device.applyRelay()
	return device.writeLED(device.statusLEDColor(online, pulse, now))
}

// statusLEDColor picks the LED color for the device's mode. ModeThermostat
// and ModeSafetySwitch run autonomously and have no use for RF status, so
// they ignore online and show their own control-loop-derived color instead
// of ModeRelay's offline/watchdog/relay indication.
func (device *Device) statusLEDColor(online, pulse bool, now int64) int32 {
	switch device.control.mode {
	case spec.ModeThermostat:
		return thermostatLEDColor(device.temperatures.samples[0], device.control.setpoint, device.control.sensorFault, pulse)
	case spec.ModeSafetySwitch:
		return safetyLEDColor(device.control.relay != 0, device.control.sensorFault, pulse)
	default:
		return statusLEDColor(online, pulse, device.control.watchdogExpired(now), device.control.relay != 0)
	}
}

func (device *Device) writeLED(rgb int32) error {
	if device.ledInitialized && rgb == device.ledRGB {
		return nil
	}
	device.ledColors[0] = color.RGBA{
		R: byte(rgb >> 16),
		G: byte(rgb >> 8),
		B: byte(rgb),
		A: 255,
	}
	if err := device.led.WriteColors(device.ledColors[:]); err != nil {
		return err
	}
	device.ledRGB = rgb
	device.ledInitialized = true
	return nil
}

// listTemperatures searches the bus once at boot and prints each DS18B20
// address as a copy-pasteable spec.DS18B20Sensor value. It binds nothing.
func (device *Device) listTemperatures() {
	var count uint8
	for {
		rom, status := device.searcher.Next(&oneWireBus)
		if status == onewire.SearchFound {
			if rom[0] == ds18b20.FamilyCode {
				if count < 255 {
					count++
				}
				print("DS18B20 ID: spec.DS18B20Sensor{")
				for index, value := range rom {
					if index > 0 {
						print(", ")
					}
					print(value)
				}
				println("}")
			}
			continue
		}
		device.searcher.Reset()
		switch {
		case status != onewire.SearchDone:
			println("1-Wire discovery failed with status", uint8(status))
		case count == 0:
			println("No DS18B20 sensors found")
		case device.temperatures.single && count > 1:
			println("Multiple DS18B20 sensors found; AnyDS18B20 supports exactly one")
		}
		return
	}
}

func halt(device *Device, message string) {
	device.control.relay = 0
	device.applyRelay()
	pinStatusLED.Low()
	println(message)
	for {
		time.Sleep(time.Second)
	}
}
