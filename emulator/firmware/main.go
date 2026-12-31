//go:build rp2040

// Test program for the emulator. It expects a device that sends back in
// endpoint 0x81 what it receives in endpoint 0x01.
package main

import (
	"machine"
	"time"

	piousb "github.com/jespino/tinygo-pio-usb"
	"github.com/jespino/tinygo-pio-usb/usbhost"
)

func main() {
	piousb.SetSystemClock()
	usb := piousb.New()
	if err := usb.Configure(piousb.Config{DP: machine.GPIO16}); err != nil {
		println("FAIL configure:", err.Error())
		return
	}
	host := usbhost.New(usb)
	for !host.Connected() {
		time.Sleep(time.Millisecond)
	}
	step, err := test(host)
	if err != nil {
		println("FAIL", step+":", err.Error())
		return
	}
	println("UNPLUG")
	for i := 0; host.Connected(); i++ {
		if i > 10 {
			println("FAIL: disconnection not detected")
			return
		}
		time.Sleep(time.Millisecond)
	}
	println("PASS")
}

type mismatch struct{}

func (mismatch) Error() string { return "wrong data" }

func test(host *usbhost.Host) (string, error) {
	dev, err := host.Enumerate()
	if err != nil {
		return "enumerate", err
	}
	println("device", dev.Descriptor.VendorID(), dev.Descriptor.ProductID(), dev.Speed.String())
	if dev.Descriptor.VendorID() != 0x1234 || dev.Descriptor.ProductID() != 0x5678 {
		return "descriptor", mismatch{}
	}
	s, err := dev.ReadString(1)
	if err != nil {
		return "string", err
	}
	if s != "PIO!" {
		return "string", mismatch{}
	}
	if _, err := dev.GetDescriptor(0x0f, 0, 0, make([]byte, 8)); err != usbhost.ErrStall {
		return "stall", mismatch{}
	}
	if err := dev.SetConfiguration(dev.Config[5]); err != nil {
		return "configure", err
	}
	out, in := dev.Endpoint(0x01), dev.Endpoint(0x81)
	if _, err := in.Poll(make([]byte, 64)); err != usbhost.ErrNAK {
		return "poll", mismatch{}
	}
	var data, got [200]byte
	for i, size := range []int{1, 7, 8, 63, 64, 65, 200} {
		for j := range data[:size] {
			switch i % 3 {
			case 0:
				data[j] = 0xff // the most bit stuffing
			case 1:
				data[j] = byte(j*37 + i)
			case 2:
				data[j] = 0
			}
		}
		if _, err := out.Write(data[:size], time.Second); err != nil {
			return "write", err
		}
		for n := 0; n < size; {
			c, err := in.Read(got[n:size], time.Second)
			if err != nil {
				return "read", err
			}
			n += c
		}
		if string(got[:size]) != string(data[:size]) {
			return "loopback", mismatch{}
		}
	}
	return "", nil
}
