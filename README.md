# tinygo-pio-usb

![USB devices in front of a USB-A socket wired to an RP2040 board](docs/img/hero.webp)

**[Documentation](https://jespino.github.io/tinygo-pio-usb/)**

USB host for TinyGo and the RP2040 on two ordinary pins, using the programmable
I/O (PIO). It needs no USB host chip and leaves the native USB port free. It
supports low-speed and full-speed devices of any class that uses control, bulk
or interrupt transfers.

It is a port of the host part of
[Pico-PIO-USB](https://github.com/sekigon-gonnoc/Pico-PIO-USB) by
sekigon-gonnoc, whose PIO programs it uses.

**Status: young.** On real hardware it has been tried with a keyboard, on a
Waveshare RP2040-Zero. The compiled firmware is also tested in an emulator with
simulated devices: see below.

## Wiring

| USB-A | RP2040 |
|---|---|
| D+ | GPIO16 |
| D− | GPIO17 |
| VBUS | 5 V |
| GND | GND |

Any other pair of consecutive pins works. With short wires you need no other
parts: the driver turns on the internal pull-downs.

For a permanent board, 22-27 Ω in series with each data line, 15 kΩ from each
one to GND and a current limit for the 5 V are recommended.

## Setup

```go
piousb.SetSystemClock() // first thing in main

usb := piousb.New()
err := usb.Configure(piousb.Config{DP: machine.GPIO16})
```

- `SetSystemClock` changes the clock from 200 to 192 MHz, which divides exactly
  to the USB frequencies. UART, SPI, I2C and PWM become 4% slower than what is
  configured in package `machine`. Time and the native USB port are not affected.
- The driver takes a whole PIO block (PIO0 by default), DMA channel 11 and
  alarm 1 of the timer.
- Interrupts are disabled during each USB transaction, for up to 100 µs at full
  speed and 250 µs at low speed.
- It does not support `-scheduler=cores`, nor the RP2350.

## Use

```go
host := usbhost.New(usb)
for !host.Connected() {
	time.Sleep(10 * time.Millisecond)
}
dev, err := host.Enumerate()                // address and descriptors
err = dev.SetConfiguration(dev.Config[5])   // enables the endpoints

n, err := dev.Control(usbhost.Setup{ /* ... */ }, buf)
n, err = dev.Endpoint(0x81).Read(buf, time.Second)
n, err = dev.Endpoint(0x01).Write(data, time.Second)
n, err = dev.Endpoint(0x82).Poll(buf)       // usbhost.ErrNAK if there is nothing
```

`dev.Descriptor` and `dev.Config` keep the raw descriptors, and `Control`
accepts any request, including `SET_CONFIGURATION` and `SET_INTERFACE`, so a
proxy can forward them unchanged.

Limits: one device, connected directly (no hubs), no isochronous transfers
(audio, video), and no use from several goroutines at the same time.

## Examples and tests

```sh
tinygo flash -target=pico -monitor ./examples/lsusb      # descriptors
tinygo flash -target=pico -monitor ./examples/hidreport  # keyboards, mice...
tinygo flash -target=waveshare-rp2040-zero ./examples/keyboard  # keyboard proxy
go test ./...                                            # packets and usbhost
cd emulator && npm install && npm test                   # the whole driver
```

`examples/keyboard` uses GPIO12 (D+) and GPIO13 (D−). It passes the keys to the
computer through the native USB port, but changes the digits to the next number:
1 types 2, and 9 types 10. `emulator/keyboard.js` tests it with a simulated
keyboard and a simulated computer.

The emulator test compiles `emulator/firmware` with TinyGo and runs it in
[rp2040js](https://github.com/wokwi/rp2040js) with a cycle-accurate model of the
PIO. A simulated device decodes the waveform of D+ and D−, checks its timing and
answers, with different delays, clock errors, NAKs and corrupted packets. It
does not model analog effects or flash cache misses.
`OPT=z npm test` uses another optimization level, and `VERBOSE=1` shows the
output of the firmware.
