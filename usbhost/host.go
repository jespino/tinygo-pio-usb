package usbhost

import (
	"errors"
	"runtime"
	"time"
)

var (
	// ErrTimeout means that the device kept answering NAK until the timeout.
	ErrTimeout = errors.New("usb: timeout")
	// ErrShortBuffer means that the buffer is smaller than Setup.Length.
	ErrShortBuffer = errors.New("usb: buffer smaller than the request length")
	// ErrDirection means that an endpoint was used in the wrong direction.
	ErrDirection = errors.New("usb: wrong endpoint direction")
	// ErrUnsupported is returned for isochronous endpoints.
	ErrUnsupported = errors.New("usb: isochronous transfers are not supported")
)

// Standard requests.
const (
	ReqGetStatus        = 0
	ReqClearFeature     = 1
	ReqSetAddress       = 5
	ReqGetDescriptor    = 6
	ReqSetConfiguration = 9
	ReqSetInterface     = 11
)

const (
	deviceAddress  = 1
	maxRetries     = 3    // consecutive failed transactions before giving up
	maxConfigSize  = 4096 // largest configuration descriptor accepted
	controlTimeout = 5 * time.Second
)

// Setup is a control request.
type Setup struct {
	RequestType uint8 // bit 7 is set for device to host requests
	Request     uint8
	Value       uint16
	Index       uint16
	Length      uint16
}

// Host manages the device attached to a controller.
type Host struct {
	c Controller
}

// New returns a host that uses the given controller.
func New(c Controller) *Host { return &Host{c: c} }

// Connected reports whether a device is attached.
func (h *Host) Connected() bool { return h.c.Connected() }

// Device is an enumerated device.
type Device struct {
	Speed      Speed
	Descriptor DeviceDescriptor
	// Config is the raw configuration descriptor, with everything that
	// follows it: interfaces, endpoints and class specific descriptors.
	Config []byte
	// Interfaces lists every alternate setting of every interface.
	Interfaces []*Interface

	c       Controller
	addr    uint8
	ep0Size uint8
	toggles [2]uint16 // next toggle, a bit per endpoint: [0] OUT, [1] IN
	alt     []altSetting
	setup   [8]byte
	bounce  [64]byte
}

type altSetting struct{ number, alternate uint8 }

// Enumerate resets the attached device, gives it an address and reads its
// descriptors. It does not configure the device: call [Device.SetConfiguration]
// before using any endpoint. A previous Device of this host is no longer valid.
func (h *Host) Enumerate() (*Device, error) {
	if !h.c.Connected() {
		return nil, ErrDisconnected
	}
	time.Sleep(100 * time.Millisecond) // debounce, USB 2.0 7.1.7.3
	if !h.c.Connected() {
		return nil, ErrDisconnected
	}
	speed, err := h.c.BusReset()
	if err != nil {
		return nil, err
	}
	time.Sleep(20 * time.Millisecond) // reset recovery is 10 ms

	d := &Device{Speed: speed, c: h.c, ep0Size: 8}
	// The first 8 bytes tell the packet size of endpoint 0.
	n, err := d.GetDescriptor(DescDevice, 0, 0, d.Descriptor[:8])
	if err != nil {
		return nil, err
	}
	if n < 8 || d.Descriptor[1] != DescDevice {
		return nil, ErrDescriptor
	}
	switch s := d.Descriptor.MaxPacketSize0(); s {
	case 8, 16, 32, 64:
		d.ep0Size = s
	default:
		return nil, ErrDescriptor
	}

	_, err = d.Control(Setup{Request: ReqSetAddress, Value: deviceAddress}, nil)
	if err != nil {
		return nil, err
	}
	d.addr = deviceAddress
	time.Sleep(10 * time.Millisecond) // set address recovery is 2 ms

	n, err = d.GetDescriptor(DescDevice, 0, 0, d.Descriptor[:])
	if err != nil {
		return nil, err
	}
	if n < len(d.Descriptor) {
		return nil, ErrDescriptor
	}
	if d.Config, err = d.ReadConfiguration(0); err != nil {
		return nil, err
	}
	if d.Interfaces, err = parseConfiguration(d, d.Config); err != nil {
		return nil, err
	}
	return d, nil
}

// GetDescriptor reads a standard descriptor into buf.
func (d *Device) GetDescriptor(kind, index uint8, lang uint16, buf []byte) (int, error) {
	return d.Control(Setup{
		RequestType: 0x80, Request: ReqGetDescriptor,
		Value: uint16(kind)<<8 | uint16(index), Index: lang, Length: uint16(len(buf)),
	}, buf)
}

// ReadConfiguration reads the raw configuration descriptor with the given
// index, which goes from 0 to Descriptor.NumConfigurations()-1.
func (d *Device) ReadConfiguration(index uint8) ([]byte, error) {
	var head [9]byte
	n, err := d.GetDescriptor(DescConfiguration, index, 0, head[:])
	if err != nil {
		return nil, err
	}
	total := le16(head[2:])
	if n < len(head) || head[1] != DescConfiguration || total < 9 || total > maxConfigSize {
		return nil, ErrDescriptor
	}
	buf := make([]byte, total)
	if n, err = d.GetDescriptor(DescConfiguration, index, 0, buf); err != nil {
		return nil, err
	}
	if n < 9 {
		return nil, ErrDescriptor
	}
	return buf[:n], nil
}

// ReadString reads a string descriptor in the first language of the device.
// Characters outside the basic multilingual plane are not decoded.
func (d *Device) ReadString(index uint8) (string, error) {
	if index == 0 {
		return "", nil
	}
	var buf [255]byte
	n, err := d.GetDescriptor(DescString, 0, 0, buf[:4])
	if err != nil {
		return "", err
	}
	if n < 4 {
		return "", ErrDescriptor
	}
	n, err = d.GetDescriptor(DescString, index, le16(buf[2:]), buf[:])
	if err != nil {
		return "", err
	}
	if n < 2 || buf[1] != DescString {
		return "", ErrDescriptor
	}
	if int(buf[0]) < n {
		n = int(buf[0])
	}
	var s []rune
	for i := 2; i+1 < n; i += 2 {
		s = append(s, rune(le16(buf[i:])))
	}
	return string(s), nil
}

// SetConfiguration selects a configuration, normally Config[5], which enables
// the endpoints of the device.
func (d *Device) SetConfiguration(value uint8) error {
	_, err := d.Control(Setup{Request: ReqSetConfiguration, Value: uint16(value)}, nil)
	return err
}

// SetInterface selects an alternate setting of an interface.
func (d *Device) SetInterface(number, alternate uint8) error {
	_, err := d.Control(Setup{
		RequestType: 0x01, Request: ReqSetInterface, Value: uint16(alternate), Index: uint16(number),
	}, nil)
	return err
}

// ClearHalt recovers an endpoint that returned [ErrStall].
func (d *Device) ClearHalt(ep *Endpoint) error {
	_, err := d.Control(Setup{RequestType: 0x02, Request: ReqClearFeature, Index: uint16(ep.Address)}, nil)
	return err
}

// Endpoint returns the endpoint with the given address in the current
// alternate settings, or nil.
func (d *Device) Endpoint(address uint8) *Endpoint {
	for _, i := range d.Interfaces {
		if i.Alternate != d.alternate(i.Number) {
			continue
		}
		for _, e := range i.Endpoints {
			if e.Address == address {
				return e
			}
		}
	}
	return nil
}

func (d *Device) alternate(number uint8) uint8 {
	for _, a := range d.alt {
		if a.number == number {
			return a.alternate
		}
	}
	return 0
}

// Control runs a control transfer and returns the number of bytes transferred
// in the data stage. data must hold at least s.Length bytes.
//
// Requests that change the configuration, an alternate setting or a halted
// endpoint also update the state kept here, so requests can be forwarded
// verbatim from another host.
func (d *Device) Control(s Setup, data []byte) (int, error) {
	return d.ControlTimeout(s, data, controlTimeout)
}

// ControlTimeout is [Device.Control] with a timeout for the whole transfer.
func (d *Device) ControlTimeout(s Setup, data []byte, timeout time.Duration) (int, error) {
	if len(data) < int(s.Length) {
		return 0, ErrShortBuffer
	}
	data = data[:s.Length]
	d.setup = [8]byte{
		s.RequestType, s.Request, byte(s.Value), byte(s.Value >> 8),
		byte(s.Index), byte(s.Index >> 8), byte(s.Length), byte(s.Length >> 8),
	}
	end := time.Now().Add(timeout)

	for try := 1; ; try++ {
		err := d.c.Setup(d.addr, &d.setup)
		if err == nil {
			break
		}
		if try >= maxRetries {
			return 0, d.failure(err)
		}
	}

	in := s.RequestType&0x80 != 0
	data1 := true
	var n int
	var err error
	if len(data) > 0 {
		if in {
			n, err = d.read(0, uint16(d.ep0Size), &data1, data, end, 0)
		} else {
			n, err = d.write(0, uint16(d.ep0Size), &data1, data, end)
		}
		if err != nil {
			return n, err
		}
	}
	// Status stage: an empty DATA1 packet in the opposite direction.
	data1 = true
	if in && len(data) > 0 {
		_, err = d.write(0, uint16(d.ep0Size), &data1, nil, end)
	} else {
		_, err = d.read(0, uint16(d.ep0Size), &data1, nil, end, 0)
	}
	if err != nil {
		return n, err
	}
	return n, d.track(s)
}

// track updates the local state after a successful request.
func (d *Device) track(s Setup) error {
	switch {
	case s.RequestType == 0x00 && s.Request == ReqSetConfiguration:
		d.toggles = [2]uint16{}
		d.alt = d.alt[:0]
		value := uint8(s.Value)
		if value == 0 || len(d.Config) < 9 || d.Config[5] == value {
			return nil
		}
		for i := uint8(0); i < d.Descriptor.NumConfigurations(); i++ {
			raw, err := d.ReadConfiguration(i)
			if err != nil {
				return err
			}
			if raw[5] == value {
				list, err := parseConfiguration(d, raw)
				if err != nil {
					return err
				}
				d.Config, d.Interfaces = raw, list
				return nil
			}
		}
		return ErrDescriptor
	case s.RequestType == 0x01 && s.Request == ReqSetInterface:
		number, alternate := uint8(s.Index), uint8(s.Value)
		found := false
		for i := range d.alt {
			if d.alt[i].number == number {
				d.alt[i].alternate = alternate
				found = true
			}
		}
		if !found {
			d.alt = append(d.alt, altSetting{number, alternate})
		}
		for _, i := range d.Interfaces {
			if i.Number == number && i.Alternate == alternate {
				for _, e := range i.Endpoints {
					d.setToggle(e.Address, false)
				}
			}
		}
	case s.RequestType == 0x02 && s.Request == ReqClearFeature && s.Value == 0:
		d.setToggle(uint8(s.Index), false)
	}
	return nil
}

func (d *Device) toggle(address uint8) bool {
	return d.toggles[address>>7]&(1<<(address&0xf)) != 0
}

func (d *Device) setToggle(address uint8, data1 bool) {
	mask := uint16(1) << (address & 0xf)
	if data1 {
		d.toggles[address>>7] |= mask
	} else {
		d.toggles[address>>7] &^= mask
	}
}

// failure replaces a transaction error with [ErrDisconnected] if the device is gone.
func (d *Device) failure(err error) error {
	if (err == ErrNoResponse || err == ErrBus) && !d.c.Connected() {
		return ErrDisconnected
	}
	return err
}

// wait pauses after the given number of consecutive NAKs, and reports false
// once the deadline has passed.
func wait(naks int, end time.Time, interval time.Duration) bool {
	if !time.Now().Before(end) {
		return false
	}
	switch {
	case interval > 0:
		time.Sleep(interval)
	case naks > 8:
		time.Sleep(200 * time.Microsecond)
	default:
		runtime.Gosched()
	}
	return true
}

// read receives packets until dst is full or a short packet arrives.
func (d *Device) read(ep uint8, size uint16, data1 *bool, dst []byte, end time.Time, interval time.Duration) (int, error) {
	total, naks, fails := 0, 0, 0
	for {
		// A packet can be larger than the space left if the caller asked for
		// less than the device has.
		buf := dst[total:]
		small := len(buf) > 0 && len(buf) < int(size)
		if small {
			buf = d.bounce[:size]
		}
		n, err := d.c.In(d.addr, ep, *data1, buf)
		switch err {
		case nil, ErrOverflow:
			*data1 = !*data1
			naks, fails = 0, 0
			if small {
				if c := copy(dst[total:], buf[:n]); c < n {
					return total + c, ErrOverflow
				}
			}
			total += n
			if err != nil {
				return total, err
			}
			if n < int(size) || total >= len(dst) {
				return total, nil
			}
		case ErrNAK:
			naks++
			fails = 0
			if !wait(naks, end, interval) {
				return total, ErrTimeout
			}
		case ErrToggle:
			fails = 0
			if !time.Now().Before(end) {
				return total, ErrTimeout
			}
		case ErrStall:
			return total, err
		default:
			if fails++; fails >= maxRetries {
				return total, d.failure(err)
			}
		}
	}
}

// write sends src, or an empty packet if src is empty.
func (d *Device) write(ep uint8, size uint16, data1 *bool, src []byte, end time.Time) (int, error) {
	total, naks, fails := 0, 0, 0
	for {
		packet := src[total:]
		if len(packet) > int(size) {
			packet = packet[:size]
		}
		err := d.c.Out(d.addr, ep, *data1, packet)
		switch err {
		case nil:
			*data1 = !*data1
			naks, fails = 0, 0
			total += len(packet)
			if total >= len(src) {
				return total, nil
			}
		case ErrNAK:
			naks++
			fails = 0
			if !wait(naks, end, 0) {
				return total, ErrTimeout
			}
		case ErrStall:
			return total, err
		default:
			if fails++; fails >= maxRetries {
				return total, d.failure(err)
			}
		}
	}
}

// Read receives data from a bulk or interrupt IN endpoint.
//
// For a bulk endpoint it returns once buf is full or the device ends the
// transfer with a short packet. For an interrupt endpoint it returns after one
// packet. The size of buf should be a multiple of MaxPacketSize; otherwise
// [ErrOverflow] is returned if data had to be dropped.
//
// On error, the returned count tells how much data was received before it.
func (e *Endpoint) Read(buf []byte, timeout time.Duration) (int, error) {
	if !e.IsIn() {
		return 0, ErrDirection
	}
	if e.Type == Isochronous {
		return 0, ErrUnsupported
	}
	if len(buf) == 0 {
		return 0, ErrShortBuffer
	}
	var interval time.Duration
	if e.Type == Interrupt {
		if len(buf) > int(e.MaxPacketSize) {
			buf = buf[:e.MaxPacketSize]
		}
		interval = time.Duration(e.Interval) * time.Millisecond
	}
	data1 := e.dev.toggle(e.Address)
	n, err := e.dev.read(e.Address&0xf, e.MaxPacketSize, &data1, buf, time.Now().Add(timeout), interval)
	e.dev.setToggle(e.Address, data1)
	return n, err
}

// Poll receives at most one packet, without waiting: it returns [ErrNAK] if
// the device has nothing to send. Use it to serve several endpoints in turns.
func (e *Endpoint) Poll(buf []byte) (int, error) {
	if len(buf) > int(e.MaxPacketSize) {
		buf = buf[:e.MaxPacketSize]
	}
	n, err := e.Read(buf, 0)
	if err == ErrTimeout {
		err = ErrNAK
	}
	return n, err
}

// Write sends data to a bulk or interrupt OUT endpoint. An empty data sends an
// empty packet. To end a bulk transfer whose size is a multiple of
// MaxPacketSize, some protocols need an empty packet after it.
func (e *Endpoint) Write(data []byte, timeout time.Duration) (int, error) {
	if e.IsIn() {
		return 0, ErrDirection
	}
	if e.Type == Isochronous {
		return 0, ErrUnsupported
	}
	data1 := e.dev.toggle(e.Address)
	n, err := e.dev.write(e.Address&0xf, e.MaxPacketSize, &data1, data, time.Now().Add(timeout))
	e.dev.setToggle(e.Address, data1)
	return n, err
}
