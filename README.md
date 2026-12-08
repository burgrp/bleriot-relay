# BleRiot Relay

TinyGo/BleRiot firmware for the PY32F003/PAN2110 relay board, with one
active-low on/off triac output, an optional watchdog lease, and up to 20 externally
powered DS18B20 thermometers. No other sensor types are supported.

The firmware has three control modes. `spec.Config.Mode` selects the mode at
build time:

- `ModeRelay` (default): the hub switches the output with RF commands.
- `ModeThermostat`: the firmware keeps a temperature near a setpoint.
- `ModeSafetySwitch`: the firmware turns the output off at a fixed
  temperature limit.

See [Modes](#modes).

## Hardware

The firmware targets `py32f003x6`: 32 KiB flash, 4 KiB RAM, and a 24 MHz
CPU clock. The schematic uses the SOP16 `PY32F003W1xSx` pinout; verify that
the fitted part has at least this memory density. The pinout and density
follow the PY32F003 Datasheet Rev1.7, Figure 3-10 and Table 1-3.

| Function | MCU pin | Schematic net |
| --- | --- | --- |
| Relay/optotriac, active low | PB1 | `~TRIAC` |
| WS2812 status LED | PB0 | `LED` |
| DS18B20 data | PA0 | `SENS` |
| PAN2110 SCK | PA2 | `RF_SCK` |
| PAN2110 bidirectional data | PA1 | `RF_DATA` |
| PAN2110 CSN, active low | PA4 | `~RF_CS` |

Unlike the SOP8 Sense board, this SOP16 board has a separate reset pin;
firmware does not rewrite the PB0/reset option byte.

Connect DS18B20s in parallel on `SENS1`:

| Pin | Connection |
| ---: | --- |
| 1 | GND |
| 2 | DQ |
| 3 | +5 V sensor supply |

R7 is a 4.7 kOhm pull-up from `SENS` to 3.3 V, on the MCU side of the
existing R6 270-ohm series resistor and BAT54S protection. Do not add a
5 V DQ pull-up. The firmware uses open-drain PA0 and a 1 MHz TIM3 counter;
it does not substitute the MCU's weak internal pull-up. Parasite power is
unsupported and reported as a sensor fault.

R7 is included in both the schematic and the updated PCB. Regenerate the
existing fabrication outputs before manufacturing this revision. Older boards
without R7 need the pull-up retrofitted before using DS18B20s.

## Modes

The mode is part of the firmware build. To change it, rebuild and reflash the
node, then restart the hub. The default mode is `ModeRelay`. A configuration
that does not set `Mode` keeps the original behavior.

### `ModeRelay` (default)

The hub switches the output with writes to `relay.state`. When
`WatchdogEnabled` is `true`, the hub must also arm the watchdog lease. The
output turns off when RF goes offline or the watchdog expires. See
[Watchdog, Offline State, And LED](#watchdog-offline-state-and-led).

### `ModeThermostat`

The firmware controls the output by itself. It does not need RF. A two-point
hysteresis loop keeps the first sensor (`DS18B20Sensors[0]`) near the setpoint.
The firmware still samples the other sensors and exports them as read-only
temperature registers, but they do not affect the output.

`Hysteresis` is the total width of the dead band, in whole degrees Celsius. It
must be greater than zero. The band is centered on the setpoint:

| `Heating` | Output turns on | Output turns off |
| --- | --- | --- |
| `true` (heating) | at `Setpoint - Hysteresis/2` or below | at `Setpoint + Hysteresis/2` or above |
| `false` (cooling) | at `Setpoint + Hysteresis/2` or above | at `Setpoint - Hysteresis/2` or below |

Between the two edges, the output keeps its last state. For example,
`Setpoint: 25` and `Hysteresis: 2` with `Heating: true` turn the output on at
24 °C and off at 26 °C. The output is off at power-up. It turns on when the
temperature reaches the "on" edge or is already beyond it.

`Setpoint` is the initial target, in whole degrees Celsius. The hub can change
it through `relay.setpoint`. The firmware ignores a written value outside -55
to 125 °C, and the hub rejects it before it sends the value. The firmware keeps
a written value in RAM only. After a reset, the firmware uses the configured
`Setpoint` again.

`relay.state` is read-only and shows the output. `Validate` rejects
`WatchdogEnabled` in this mode.

If the sensor is missing or faulted, the output turns off. After the sensor
recovers, the output follows the temperature again. There is no latch.

### `ModeSafetySwitch`

The firmware protects a load. It does not need RF. The hub cannot change the
trip temperature, because `SafetyLimit` is fixed in the firmware. The firmware
monitors every sensor, and the sensor with the worst reading controls the output
(worst-of-N). Use explicit sensor addresses for more than one sensor.

`SafetyLimit` is the trip temperature, in whole degrees Celsius. `TripBelow`
selects the direction. The default, `false`, trips on overtemperature. `true`
trips on undertemperature, for example for freeze protection. The hysteresis
band lies on the safe side of the limit, so the output never stays on past the
limit.

| `TripBelow` | Output turns off | Output turns on again |
| --- | --- | --- |
| `false` | any sensor at `SafetyLimit` or above | every sensor at `SafetyLimit - Hysteresis` or below |
| `true` | any sensor at `SafetyLimit` or below | every sensor at `SafetyLimit + Hysteresis` or above |

For example, `SafetyLimit: 90` and `Hysteresis: 2` turn the output off at 90 °C
and on again at 88 °C.

The first valid sample after power-up or after a sensor fault ignores the band.
The output turns on when every sensor is strictly on the safe side of the limit
(below it, or above it with `TripBelow`). The band holds the output off only
after a trip.

Two read-only registers show the state:

- `relay.alarm` (tag 1) is `false` while the output is on and `true` while the
  output is off. The alarm changes from `false` to `true` when a sensor reaches
  `SafetyLimit`.
- `relay.limit` (tag 4) shows `SafetyLimit` in degrees Celsius.

The output is also off, and the alarm is `true`, when a sensor is missing or
faulted, and after power-up until every sensor has given a valid sample. The LED
shows the cause: steady red for a trip, blinking red for a sensor fault.
`Validate` rejects `WatchdogEnabled` in this mode.

**Caution.** This mode is a software function on a general-purpose
microcontroller. It is not a certified safety device. A triac can fail in the
on state, and then the firmware cannot switch the load off. Where a failure can
cause fire or injury, also fit an independent, certified thermal cutout.

### RF independence

`ModeThermostat` and `ModeSafetySwitch` do not depend on RF. The control loop
runs from temperature alone. It keeps running when RF is offline and when the
radio does not start. RF only gives access to the registers.

## Registers

The Registry name starts with the inventory instance name. The examples use the
name `relay`. Each mode exports a different set of registers:

| Registry name | Wire tag | Type | `ModeRelay` | `ModeThermostat` | `ModeSafetySwitch` |
| --- | ---: | --- | --- | --- | --- |
| `relay.state` | 1 | bool | Read/write | Read-only | Not exported |
| `relay.alarm` | 1 | bool | Not exported | Not exported | Read-only |
| `relay.watchdog` | 2 | int, seconds | Read/write, if enabled | Not exported | Not exported |
| `relay.setpoint` | 3 | float, degrees Celsius | Not exported | Read/write | Not exported |
| `relay.limit` | 4 | float, degrees Celsius | Not exported | Not exported | Read-only |
| `relay.temperature` | 256 | float, degrees Celsius | Read-only | Read-only | Read-only |

The development inventory uses `ModeRelay` with the watchdog and one
temperature sensor.

`relay.state` reports the commanded output, not electrical load feedback.
Wire boolean values are normalized to 0 or 1. NULL relay writes and unknown
or read-only writes are ignored, matching CPG's boolean-output behavior;
write `false` explicitly to turn the relay off.

In `ModeSafetySwitch`, `relay.alarm` replaces `relay.state` on the same tag.
Its value is the inverse of the output. `relay.setpoint` and `relay.limit` use
the same signed Q12.4 wire format as the temperature registers.

Temperature tags are permanently reserved as 256-275, matching Sense's
dedicated DS18B20 range. With multiple configured sensors, Registry names
are `relay.temperature.1`, `relay.temperature.2`, and so on. Temperatures
are transmitted as signed Q12.4 integers and converted to Celsius in the
hub without losing the 1/16-degree resolution.

The number of temperature registers is inventory configuration, not bus
search order or the number of currently connected sensors. In `ModeRelay`, an
empty sensor list exports only the state and, if enabled, the watchdog. With
`WatchdogEnabled: false`, the watchdog register is absent, including when
sensors are enabled. Tags 2, 3, and 4 remain reserved when a mode does not
export them, and temperature tags never shift. The development inventory's
one-temperature-register configuration exports a NULL temperature if no sensor
is connected. Tags must not be renumbered or reused.

## Watchdog, Offline State, And LED

This section describes `ModeRelay`. `ModeThermostat` and `ModeSafetySwitch` do
not use a watchdog and do not depend on RF. Their LED is described in
[Thermostat And Safety Switch LED](#thermostat-and-safety-switch-led).

The relay always starts off. Firmware preloads PB1 high before enabling its
output driver, avoiding an active-low startup pulse.

`WatchdogEnabled` is a boolean firmware configuration property and defaults to
`false`. Set it to `true` to export `watchdog` and enforce its lease. When
disabled or omitted, relay writes need no lease, tag 2 reads return NULL and
writes are ignored, and there is no watchdog-expired blue indication.
Startup-off and RF-loss safety remain active in both modes.

An enabled watchdog starts expired. Positive writes arm a lease, clamped to
60 seconds. Reads return the remaining whole seconds rounded up.
Zero, negative, and NULL watchdog
writes expire the lease immediately. While expired, relay SETs are acknowledged
but ignored. Expiry clears the retained relay command and drives PB1 high.
Re-arming alone never restores the old command; send a fresh relay SET.

The node starts RF-offline. The default five-second timeout without a valid
BleRiot packet forces the same relay-off state and clears the retained command,
matching REG6. The development inventory explicitly selects five seconds;
external inventories can override it with `Instance.OnlineTimeout`.
Reconnection does not restore the command. If enabled, a still-active watchdog lease
is retained across RF loss; renew it if necessary and send a fresh relay SET.
A radio initialization failure also leaves the output off and runs the offline
heartbeat. The firmware runs the same main loop if the radio does not start.
`ModeThermostat` and `ModeSafetySwitch` therefore keep control (see
[RF independence](#rf-independence)).

| Status | LED |
| --- | --- |
| RF offline, regardless of watchdog | Orange-red `0xff3000`, 200 ms on / 800 ms off |
| Online, enabled watchdog expired | Pure blue `0x0000ff`, 200 ms on / 800 ms off |
| Online, watchdog disabled or armed, relay off | Steady amber `0xa05000` |
| Online, watchdog disabled or armed, relay on | Steady green `0x00ff10` |

The heartbeat comes from BleRiot's status phase. Colors match CPG, with
REG6's global brightness limit of 128/255.
The firmware uses `WriteColors` to send GRB (green, red, blue) data and apply
the brightness limit. RF offline has priority over watchdog expiry.
Temperature faults do not change the output or its LED status.

### Thermostat And Safety Switch LED

`ModeThermostat` and `ModeSafetySwitch` do not use RF status. Their LED never
shows the offline heartbeat:

| Mode | Condition | LED |
| --- | --- | --- |
| `ModeThermostat` | Sensor below setpoint | Steady pure blue `0x0000ff` |
| `ModeThermostat` | Sensor at or above setpoint | Steady pure red `0xff0000` |
| `ModeSafetySwitch` | `relay.alarm` is `false` (output on) | Steady green `0x00ff10` |
| `ModeSafetySwitch` | `relay.alarm` is `true` (output off) | Steady pure red `0xff0000` |
| Either mode | Sensor missing or faulted | Blinking pure red `0xff0000`, 200 ms on / 800 ms off |

The thermostat LED compares the temperature with the setpoint. It does not show
the output, and it does not depend on `Heating`. The safety switch LED shows
the alarm. A missing or faulted sensor blinks red instead of showing a steady
color, so the blinking red differs from a normal trip.

## Firmware Configuration

Edit `relayConfig` in [`fw/cmd/dev/main.go`](fw/cmd/dev/main.go).
The same config is passed to `spec.TypeForConfig` and baked into the firmware,
keeping the hub register table and node layout consistent. The default
configuration is `ModeRelay`:

```go
var relayConfig = spec.Config{
    WatchdogEnabled: true,
    SampleIntervalMilliseconds: 1000,
    DS18B20Sensors: []spec.DS18B20Sensor{spec.AnyDS18B20},
}
```

To disable the watchdog, set `WatchdogEnabled: false` or omit the property.
Rebuild/reflash the node and restart the hub after changing it so register
export and firmware enforcement stay consistent.

To use `ModeThermostat`, set `Mode` and the matching fields. `WatchdogEnabled`
must stay `false`. This example heats: the output turns on at 24.5 °C or below
and off at 25.5 °C or above.

```go
var relayConfig = spec.Config{
    Mode:       spec.ModeThermostat,
    Heating:    true,
    Setpoint:   25,
    Hysteresis: 1,
    DS18B20Sensors: []spec.DS18B20Sensor{spec.AnyDS18B20},
}
```

To use `ModeSafetySwitch`, set `SafetyLimit` and `Hysteresis`. This example turns
the output off at 90 °C and on again at 88 °C or below. Set `TripBelow: true`
for freeze protection.

```go
var relayConfig = spec.Config{
    Mode:        spec.ModeSafetySwitch,
    SafetyLimit: 90,
    Hysteresis:  2,
    DS18B20Sensors: []spec.DS18B20Sensor{spec.AnyDS18B20},
}
```

`Setpoint`, `Hysteresis`, and `SafetyLimit` are whole degrees Celsius. The
firmware converts them once at startup to the DS18B20 raw format with an
integer multiply. This adds no floating-point code to the flash of this MCU,
which has no FPU.

`spec.DS18B20Sensor` is the 8-byte ROM address of one sensor (`[8]byte`). Each
entry uses one of two addressing variants:

| Variant | Config | Behavior |
| --- | --- | --- |
| Explicit address | `spec.DS18B20Sensor{0x28, ...}` | Selects one sensor by its ROM address. Required for more than one sensor. |
| Any sensor | `spec.AnyDS18B20` (all zeros) | Uses no address (1-Wire Skip ROM). You can replace the sensor without a reboot. |

An explicit address must have family code 0x28 and a valid CRC. It must be
unique. At boot, the firmware prints each address that it finds over RTT as a
`spec.DS18B20Sensor{...}` value. Copy these values into the slice, in the order
of the temperature registers.

`spec.AnyDS18B20` is for one sensor that technicians can replace without
setting an address. Go cannot declare an array constant, so it is a
package-level variable. Do not change it. `IsAny()` tests for it. It must be the
only entry. `Validate` rejects it in a list of several sensors.

With `spec.AnyDS18B20`, the firmware sends commands to whatever sensor is on the
bus:

- If you unplug the sensor, the temperature becomes NULL. In `ModeThermostat`
  and `ModeSafetySwitch`, the output also turns off.
- If you connect a new sensor, the firmware configures it again. The
  temperature recovers with no reboot and no configuration change.
- The firmware does not read the ROM, so it does not check the family code. Use
  an explicit address to make sure that the sensor is a DS18B20.
- A second sensor on the bus usually corrupts the reads, so the temperature
  becomes NULL. The CRC check cannot catch every corrupted read. The firmware
  prints a warning at boot if it finds more than one sensor. Do not use
  `spec.AnyDS18B20` where a second sensor can be on the bus.

**Migration.** `spec.DS18B20Sensor` was a struct with an `ID` field. It is now
the address array. Replace `spec.DS18B20Sensor{ID: x}` with `x`. A zero ID
formerly bound to the only sensor that the firmware found at boot. It now
selects any sensor.

To disable temperatures, use `DS18B20Sensors: nil`. Up to 20 entries are
supported (`ModeThermostat` and `ModeSafetySwitch` require at least one).
Rebuild/reflash the node and restart the hub after changing the list.
An external inventory can use `RegistryNames` to give tags meaningful
deployment-specific names without changing their wire identities.

Sampling defaults to 1000 ms; intervals below 800 ms are raised to 800 ms.
Firmware configures addressed sensors for volatile 12-bit resolution,
broadcasts one conversion, waits the full 800 ms while servicing RF and
watchdog/LED status, then reads at most one sensor per main-loop pass.
The interval is measured from conversion start, and a large sensor bank
stretches the cycle rather than producing a blocking catch-up batch.

The shared 1-Wire driver checks the ROM CRC, the scratchpad CRC, the sensor
power, the configuration, and the temperature range of addressed sensors. For
`spec.AnyDS18B20`, the firmware checks the scratchpad CRC, the power, the
configuration, and the range, but not the ROM. Failed sensors become NULL
independently, and the firmware retries them. A missing or stuck-low bus
invalidates all temperature samples. The firmware reports faults over RTT. A
sensor that is missing at boot, or that you replace later, is picked up in a
later sample cycle. In `ModeThermostat` and `ModeSafetySwitch`, a NULL sensor
also turns the output off and blinks the LED red (see
[Thermostat And Safety Switch LED](#thermostat-and-safety-switch-led)).

## Build And Run

The importable firmware module and specification are in [`fw/`](fw/).
External inventories import:

```go
import "github.com/burgrp/bleriot-relay/fw/spec"
```

Dependencies are pinned in [`fw/go.mod`](fw/go.mod). Use Go 1.25.2 or newer,
TinyGo with `py32f003x6` support, GNU Arm Embedded binutils, and pyOCD with
the Puya PY32F003 pack. The build profile uses scheduler-none, a 1 KiB system
stack, leaking GC, and RTT serial.

The configurations below were built with Go 1.26.3 and TinyGo
0.42.0-dev-f8e1f465 / LLVM 18.1.8. They use the default sample interval. The
flash size includes initialized data. The firmware needs at most 18,968 of the
32,768 bytes of flash.

| Mode | Watchdog | Temperature registers | Flash | Reserved RAM |
| --- | --- | ---: | ---: | ---: |
| Relay | Disabled | 0 | 16,640 bytes | 2,236 bytes |
| Relay | Disabled | 1, `AnyDS18B20` | 18,428 bytes | 2,236 bytes |
| Relay | Disabled | 20, explicit addresses | 18,860 bytes | 2,236 bytes |
| Relay | Enabled | 0 | 16,676 bytes | 2,236 bytes |
| Relay | Enabled | 1, `AnyDS18B20` | 18,444 bytes | 2,236 bytes |
| Relay | Enabled | 20, explicit addresses | 18,880 bytes | 2,236 bytes |
| Thermostat | Not available | 1, `AnyDS18B20` | 18,528 bytes | 2,236 bytes |
| Thermostat | Not available | 20, explicit addresses | 18,968 bytes | 2,236 bytes |
| Safety switch | Not available | 1, `AnyDS18B20` | 18,532 bytes | 2,236 bytes |
| Safety switch | Not available | 20, explicit addresses | 18,964 bytes | 2,236 bytes |

The sensor count changes the flash size more than the mode does. For the same
sensor count, the modes differ by 110 bytes or less.

Reserved RAM includes the 1,024-byte system stack and static data. It leaves
1,860 bytes for the heap. Host tests verify allocation-free steady-state
control, thermostat and safety switch evaluation, and temperature sampling.
They also cover optional-watchdog behavior, fail-safe behavior, worst-of-N
sensor aggregation, power-up and fault recovery of the safety switch, setpoint
range checks, control without RF, LED priority and colors, sensor replacement,
sensor isolation and recovery, timing, and the register and conversion
contract. The updated schematic and PCB pass ERC, DRC, and schematic parity
checks. The safety switch firmware ran on a bench node with one
`spec.AnyDS18B20` sensor. This file records no other hardware test.

```sh
go -C fw test ./...
make -C fw build
go -C fw run ./cmd/dev node gen --name relay
make -C fw install-pack
make -C fw flash
```

The default ELF and size report are generated under
[`fw/.bleriot/firmware/relay/`](fw/.bleriot/firmware/relay/), not directly in
the firmware module directory.

The flash target programs the board and opens RTT. Confirm the intended
board and probe before using it. The SOP16 SWD pins are PA13 (DIO) and
PA14/PF1 (CLK); `X1` has no target-voltage or reset connection.

The `make` targets use the inventory instance `relay`. To build or flash another
instance, use its name:

```sh
go -C fw run ./cmd/dev node build --name <instance> --flash --rtt
```

The control logic runs in the node. After you change the firmware or the
configuration, reflash the node. Restarting the hub only updates the register
table. A node with old firmware keeps its old behavior.

**The checked-in development inventory uses an intentionally public bench
address and all-zero XTEA key on RF channel 37 / S8. Do not deploy this identity.**
Use `make -C fw new` to generate private provisioning for your own inventory,
kept outside tracked source. Never commit production keys. External inventories
can import this specification and build their own baked identity.

With a Registry server and the matching MCP2210/PAN2110 hub dongle:

```sh
go -C fw run ./cmd/dev hub --registry http://localhost:8080 --diagnostics rf
```

In `ModeRelay`, when the watchdog is enabled, renew `relay.watchdog` before you
command `relay.state`. The hub polls the temperature registers. Measurements do
not need an armed output watchdog.

## Bench Validation

Start with an isolated low-voltage supply and no mains connected:

1. Confirm PB1 stays high at power-up and the LED shows the offline heartbeat.
2. Start RF traffic, arm a short watchdog, and send fresh on/off commands.
   Confirm PB1 is low only for the on command and the LED is green/amber.
3. Stop watchdog renewals while maintaining RF traffic. Confirm PB1 goes
   high, state reads false, and the LED blinks blue. Re-arm without a relay
   SET and verify the output remains off.
4. Command on, stop RF traffic for five seconds, and confirm output off
   with the orange-red heartbeat. Restore RF without a relay SET and verify
   it remains off.
5. Verify R7 is fitted, test zero/one/multiple DS18B20s, and use explicit ROM
   IDs for multidrop. Check negative temperatures, unplug one sensor, and
   confirm its NULL does not invalidate neighboring sensors.
6. Repeat watchdog/RF-loss tests during conversion and addressed reads.
   Scope the 1-Wire waveform and test the actual cable/sensor population.
7. Rebuild with `WatchdogEnabled: false` and restart the hub. Verify watchdog
   is absent, relay SETs work without a lease, online status is steady amber/green,
   and RF loss still switches the output off with the orange-red heartbeat.
8. Rebuild with `ModeThermostat` (see
   [Firmware Configuration](#firmware-configuration)).
   1. Heat and cool the sensor. Confirm that the output turns on at the "on"
      edge of the band and off at the "off" edge. Confirm that the LED is
      steady blue below the setpoint and steady red at or above it.
   2. Write `relay.setpoint` from the hub. Confirm that the band moves. Write
      a value outside -55 to 125 °C. Confirm that the setpoint does not change.
   3. Reset the node. Confirm that the configured setpoint returns.
   4. Disconnect RF, or power up without a hub. Confirm that the output keeps
      following the temperature.
   5. Unplug the sensor. Confirm that the output turns off and the LED blinks
      red. Reconnect the sensor. Confirm that normal operation resumes without
      a reboot.
9. Rebuild with `ModeSafetySwitch` and several sensors with explicit addresses
   (see [Firmware Configuration](#firmware-configuration)).
   1. Confirm that `relay.limit` shows the configured limit and that a write
      does not change it.
   2. Power up with all sensors below the limit, and with the hottest sensor
      inside the hysteresis band. Confirm that the output is on, `relay.alarm`
      is `false`, and the LED is green.
   3. Heat one sensor to the limit. Confirm that the output turns off,
      `relay.alarm` becomes `true`, and the LED is steady red.
   4. Cool the sensor to just below the limit. Confirm that the output stays
      off. Cool it to `SafetyLimit - Hysteresis`. Confirm that the output turns
      on again.
   5. Unplug one sensor. Confirm that the output turns off and the LED blinks
      red, although the other sensors are in range.
10. Rebuild with one `spec.AnyDS18B20` sensor. Confirm that the temperature
    reads correctly. Unplug the sensor. Confirm that the temperature becomes
    NULL. Connect a different sensor. Confirm that the temperature returns
    within a few sample intervals, with no reboot. Connect a second sensor.
    Confirm that the temperature becomes NULL.

The triac output is on/off only, not a dimmer. Mains testing, load suitability,
protection, isolation, enclosure, and thermal checks require qualified personnel.
Firmware builds and host tests do not replace electrical or hardware-in-loop
validation.
