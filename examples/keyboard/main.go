//go:build rp2040

// A keyboard proxy: what is typed on a keyboard connected to the PIO port goes
// to the computer connected to the native USB port, but digits become the next
// number: 1 types 2, and 9 types 10.
//
//	tinygo flash -target=waveshare-rp2040-zero ./examples/keyboard
//
// The serial port shows what is happening:
//
//	tinygo monitor -target=waveshare-rp2040-zero
package main

import (
	"machine"
	"machine/usb/hid"
	"runtime/volatile"
	"time"

	piousb "github.com/jespino/tinygo-pio-usb"
	"github.com/jespino/tinygo-pio-usb/examples/keyboard/remap"
	"github.com/jespino/tinygo-pio-usb/usbhost"
)

// D- is the next pin, GPIO13.
const pinDP = machine.GPIO12

const ledNumLock = 1

// output is the keyboard that the computer sees. It is used instead of package
// machine/usb/hid/keyboard to forward reports as they are.
type output struct {
	busy volatile.Register8 // a report is waiting for the computer to read it
	leds volatile.Register8
}

var computer output

func init() { hid.SetHandler(&computer) }

// TxHandler runs in an interrupt when the computer has read a report.
func (o *output) TxHandler() bool {
	o.busy.Set(0)
	return false
}

// RxHandler runs in an interrupt when the computer changes the LEDs.
func (o *output) RxHandler(b []byte) bool {
	if len(b) >= 2 && b[0] == 2 {
		o.leds.Set(b[1])
	}
	return true
}

func (o *output) send(r remap.Report) {
	if !machine.USBDev.InitEndpointComplete {
		return
	}
	// The computer does not read reports while it is suspended.
	for i := 0; o.busy.Get() != 0 && i < 500; i++ {
		time.Sleep(time.Millisecond)
	}
	var b [9]byte
	b[0] = 2 // report ID of the keyboard in the descriptor of TinyGo
	copy(b[1:], r[:])
	o.busy.Set(1)
	hid.SendUSBPacket(b[:])
}

func main() {
	piousb.SetSystemClock()
	usb := piousb.New()
	if err := usb.Configure(piousb.Config{DP: pinDP}); err != nil {
		for {
			println("error:", err.Error())
			time.Sleep(time.Second)
		}
	}
	host := usbhost.New(usb)
	println("waiting for a keyboard")
	for {
		if host.Connected() {
			if err := run(host); err != nil {
				println("keyboard:", err.Error())
			}
			computer.send(remap.Report{}) // do not leave keys pressed
		}
		time.Sleep(100 * time.Millisecond)
	}
}

type notKeyboard struct{}

func (notKeyboard) Error() string { return "the device is not a keyboard" }

// run forwards keys until the keyboard fails or is disconnected.
func run(host *usbhost.Host) error {
	dev, err := host.Enumerate()
	if err != nil {
		return err
	}
	number, input := findKeyboard(dev)
	if input == nil {
		// Wait for another device.
		println("keyboard:", notKeyboard{}.Error())
		for host.Connected() {
			time.Sleep(50 * time.Millisecond)
		}
		return usbhost.ErrDisconnected
	}
	if err := dev.SetConfiguration(dev.Config[5]); err != nil {
		return err
	}
	// Boot protocol: reports have a fixed format.
	_, err = dev.Control(usbhost.Setup{RequestType: 0x21, Request: 0x0b, Index: number}, nil)
	if err != nil {
		return err
	}
	// Report only changes. This request is optional.
	_, err = dev.Control(usbhost.Setup{RequestType: 0x21, Request: 0x0a, Index: number}, nil)
	if err != nil && err != usbhost.ErrStall {
		return err
	}
	println("keyboard ready")

	var keys remap.Remapper
	var buf [64]byte
	leds := ^computer.leds.Get()
	for host.Connected() {
		if l := computer.leds.Get(); l != leds {
			leds = l
			buf[0] = l
			_, err := dev.Control(usbhost.Setup{
				RequestType: 0x21, Request: 0x09, Value: 0x0200, Index: number, Length: 1,
			}, buf[:1])
			if err != nil && err != usbhost.ErrStall {
				return err
			}
		}
		n, err := input.Poll(buf[:])
		switch {
		case err == usbhost.ErrNAK:
			time.Sleep(time.Millisecond)
		case err != nil:
			return err
		case n >= 8:
			var r remap.Report
			copy(r[:], buf[:])
			keys.Update(r, leds&ledNumLock != 0, computer.send)
		}
	}
	return usbhost.ErrDisconnected
}

// findKeyboard returns the interface number and the endpoint of a keyboard.
func findKeyboard(dev *usbhost.Device) (uint16, *usbhost.Endpoint) {
	for _, i := range dev.Interfaces {
		if i.Class != 3 || i.SubClass != 1 || i.Protocol != 1 || i.Alternate != 0 {
			continue
		}
		for _, e := range i.Endpoints {
			if e.IsIn() && e.Type == usbhost.Interrupt {
				return uint16(i.Number), e
			}
		}
	}
	return 0, nil
}
