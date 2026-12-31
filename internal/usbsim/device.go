// Package usbsim simulates a USB device at the transaction level, for tests.
package usbsim

import "github.com/jespino/tinygo-pio-usb/usbhost"

// Request is a control request that reached the device.
type Request struct {
	Setup [8]byte
	Data  []byte
}

// Device is a device with a bulk loopback (EP 1 IN and OUT) and an interrupt
// IN endpoint (EP 2). It has two alternate settings.
type Device struct {
	LowSpeed  bool
	Unplugged bool
	NAKs      int   // NAKs before each successful data packet
	LoseACKs  int   // data packets to resend as if the host ACK was lost
	Failures  int   // transactions to ignore
	Stalled   uint8 // address of a halted endpoint
	Reports   [][]byte

	Address  uint8
	Config   uint8
	Requests []Request
	Loop     []byte

	setup   [8]byte
	inData  []byte
	outData []byte
	in1     bool // next toggle of the endpoint 0 stages
	stall   bool
	newAddr uint8
	tog     [2][16]bool
	naks    int
	resend  int // size of the bulk packet whose ACK was lost
}

var DeviceDescriptor = []byte{18, 1, 0x00, 0x02, 0, 0, 0, 16, 0x34, 0x12, 0x78, 0x56, 0x00, 0x01, 1, 2, 0, 1}

var ConfigDescriptor = []byte{
	9, 2, 55, 0, 1, 7, 0, 0x80, 50,
	9, 4, 0, 0, 3, 0xff, 0, 0, 0,
	7, 5, 0x81, 2, 64, 0, 0,
	7, 5, 0x01, 2, 64, 0, 0,
	7, 5, 0x82, 3, 8, 0, 1,
	9, 4, 0, 1, 1, 0xff, 0, 0, 0,
	7, 5, 0x81, 2, 32, 0, 0,
}

// BusReset puts the device in its default state.
func (d *Device) BusReset() {
	d.Address, d.Config, d.stall = 0, 0, false
	d.tog = [2][16]bool{}
}

func (d *Device) silent(addr uint8) bool {
	if d.Unplugged || addr != d.Address {
		return true
	}
	if d.Failures > 0 {
		d.Failures--
		return true
	}
	return false
}

func (d *Device) nak() bool {
	if d.naks < d.NAKs {
		d.naks++
		return true
	}
	d.naks = 0
	return false
}

func (d *Device) Setup(addr uint8, p [8]byte) error {
	if d.silent(addr) {
		return usbhost.ErrNoResponse
	}
	d.setup, d.outData, d.inData, d.stall, d.in1 = p, nil, nil, false, true
	d.naks = 0
	length := int(p[6]) | int(p[7])<<8
	if p[0]&0x80 != 0 {
		data := d.descriptor(p)
		if data == nil {
			d.stall = true
		} else if len(data) > length {
			data = data[:length]
		}
		d.inData = data
		d.Requests = append(d.Requests, Request{Setup: p})
	} else if length == 0 {
		d.execute()
	}
	return nil
}

func (d *Device) descriptor(p [8]byte) []byte {
	if p[1] != 6 {
		return nil
	}
	switch p[3] {
	case 1:
		return DeviceDescriptor
	case 2:
		return ConfigDescriptor
	case 3:
		switch p[2] {
		case 0:
			return []byte{4, 3, 9, 4}
		case 1:
			return []byte{8, 3, 'A', 0, 'c', 0, 'm', 0}
		case 2:
			return []byte{6, 3, 0xf1, 0, 'x', 0}
		}
	}
	return nil
}

func (d *Device) execute() {
	d.Requests = append(d.Requests, Request{d.setup, append([]byte(nil), d.outData...)})
	switch {
	case d.setup[0] == 0 && d.setup[1] == 5:
		d.newAddr = d.setup[2] // applied after the status stage
	case d.setup[0] == 0 && d.setup[1] == 9:
		d.Config = d.setup[2]
		d.tog = [2][16]bool{}
	case d.setup[0] == 1 && d.setup[1] == 11:
		d.tog = [2][16]bool{}
	case d.setup[0] == 2 && d.setup[1] == 1:
		if d.Stalled == d.setup[4] {
			d.Stalled = 0
		}
		d.tog[d.setup[4]>>7][d.setup[4]&0xf] = false
	case d.setup[0] == 0x40:
	default:
		d.stall = true
	}
}

// In returns the packet that the device sends and its toggle. acked tells
// whether the host will acknowledge it, which depends on the toggle.
func (d *Device) In(addr, ep uint8, want1 bool) (data []byte, is1 bool, err error) {
	if d.silent(addr) {
		return nil, false, usbhost.ErrNoResponse
	}
	if ep == 0 {
		if d.stall {
			return nil, false, usbhost.ErrStall
		}
		if d.nak() {
			return nil, false, usbhost.ErrNAK
		}
		if d.setup[0]&0x80 == 0 { // status stage
			if d.newAddr != 0 {
				d.Address, d.newAddr = d.newAddr, 0
			}
			return nil, true, nil
		}
		n := min(len(d.inData), int(DeviceDescriptor[7]))
		data, is1 = d.inData[:n], d.in1
		if d.loseACK() {
			return data, is1, nil
		}
		d.inData = d.inData[n:]
		d.in1 = !d.in1
		return data, is1, nil
	}
	if d.Stalled == ep|0x80 {
		return nil, false, usbhost.ErrStall
	}
	if d.Config == 0 {
		return nil, false, usbhost.ErrNoResponse
	}
	if d.nak() {
		return nil, false, usbhost.ErrNAK
	}
	is1 = d.tog[1][ep]
	switch ep {
	case 1:
		if len(d.Loop) == 0 {
			return nil, false, usbhost.ErrNAK
		}
		// A repeated packet must be identical, even if there is more data now.
		n := d.resend
		if n == 0 {
			n = min(len(d.Loop), 64)
		}
		data = append([]byte(nil), d.Loop[:n]...)
		if d.loseACK() {
			d.resend = n
			return data, is1, nil
		}
		d.resend = 0
		d.Loop = d.Loop[n:]
	case 2:
		if len(d.Reports) == 0 {
			return nil, false, usbhost.ErrNAK
		}
		data = d.Reports[0]
		if d.loseACK() {
			return data, is1, nil
		}
		d.Reports = d.Reports[1:]
	default:
		return nil, false, usbhost.ErrNoResponse
	}
	d.tog[1][ep] = !is1
	return data, is1, nil
}

func (d *Device) loseACK() bool {
	if d.LoseACKs > 0 {
		d.LoseACKs--
		return true
	}
	return false
}

func (d *Device) Out(addr, ep uint8, data1 bool, src []byte) error {
	if d.silent(addr) {
		return usbhost.ErrNoResponse
	}
	if ep == 0 {
		if d.stall {
			return usbhost.ErrStall
		}
		if d.nak() {
			return usbhost.ErrNAK
		}
		if d.setup[0]&0x80 != 0 { // status stage
			return nil
		}
		if data1 == d.in1 {
			d.in1 = !d.in1
			d.outData = append(d.outData, src...)
			if len(d.outData) >= int(d.setup[6])|int(d.setup[7])<<8 {
				d.execute()
			}
		}
		return nil
	}
	if d.Stalled == ep {
		return usbhost.ErrStall
	}
	if d.Config == 0 || ep != 1 {
		return usbhost.ErrNoResponse
	}
	if d.nak() {
		return usbhost.ErrNAK
	}
	if data1 != d.tog[0][ep] {
		return nil // repeated packet: acknowledged and dropped
	}
	d.tog[0][ep] = !data1
	d.Loop = append(d.Loop, src...)
	return nil
}
