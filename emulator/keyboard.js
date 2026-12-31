// Tests examples/keyboard: a simulated keyboard is connected to the PIO port and
// a simulated computer to the native USB port.
import { build, CLOCK, simulate } from './simulate.js';
import { USBDevice } from './usbdevice.js';

class Keyboard extends USBDevice {
  constructor(options) {
    super({ lowSpeed: true, ...options });
    this.maxPacket = 8; // one report in each packet
    this.boot = false;
    this.leds = null;
  }
  makeDescriptors() {
    return {
      1: [18, 1, 0x10, 1, 0, 0, 0, 8, 0x34, 0x12, 0x78, 0x56, 0, 1, 0, 0, 0, 1],
      2: [9, 2, 34, 0, 1, 1, 0, 0xa0, 50, 9, 4, 0, 0, 1, 3, 1, 1, 0,
        9, 0x21, 0x11, 1, 0, 1, 0x22, 63, 0, 7, 5, 0x81, 3, 8, 0, 10],
    };
  }
  classRequest(s, control) {
    if (s[0] !== 0x21) return false;
    if (s[1] === 0x0b) this.boot = s[2] === 0;
    else if (s[1] === 9) control.onData = (d) => { this.leds = d[0]; };
    else return false; // SET_IDLE is optional: stall
    return true;
  }
  report(mods, ...keys) { this.loop.push(mods, 0, ...keys, ...Array(6 - keys.length).fill(0)); }
}

// The computer. Endpoint numbers are those of TinyGo's descriptor.
class Computer {
  constructor(mcu) {
    const usb = (this.usb = mcu.usbCtrl);
    this.text = '';
    this.last = [];
    this.configured = false;
    this.stage = 0;
    const requests = [[0, 5, 1, 0, 0, 0, 0, 0], [0, 9, 1, 0, 0, 0, 0, 0]];
    usb.onUSBEnabled = () => usb.resetDevice();
    usb.onResetReceived = () => usb.sendSetupPacket(new Uint8Array(requests[0]));
    usb.onEndpointWrite = (ep, data) => {
      usb.sieStatus |= 1 << 30; // ACK_REC: rp2040js does not set it for devices
      if (ep === 0 && data.length === 0) {
        if (++this.stage === 1) usb.sendSetupPacket(new Uint8Array(requests[1]));
        else this.configured = true;
      } else if (data.length === 9 && data[0] === 2) this.receive([...data.slice(1)]);
    };
    usb.onEndpointRead = (ep, size) => { if (ep !== 0) (this.reads ??= {})[ep] = size; };
  }
  setLeds(value) {
    // The HID OUT endpoint is the highest one that waits for data.
    const ep = Math.max(...Object.keys(this.reads ?? {}).map(Number));
    this.usb.endpointReadDone(ep, new Uint8Array([2, value]));
  }
  receive(r) {
    for (const k of r.slice(2)) {
      if (!k || this.last.includes(k)) continue;
      const c = k < 0x1e ? String.fromCharCode(93 + k) : k <= 0x27 ? '1234567890'[k - 0x1e] : k >= 0x59 && k <= 0x62 ? '1234567890'[k - 0x59] : '?';
      this.text += r[0] ? `<${c}>` : c;
    }
    this.last = r.slice(2);
    this.lastReport = r;
  }
}

const code = (c) => (c >= 'a' ? c.charCodeAt(0) - 93 : c === '0' ? 0x27 : 0x1d + Number(c));
const elf = build('waveshare-rp2040-zero', 'usb', './examples/keyboard');
let failed = false;
for (const lowSpeed of [true, false]) {
  const kb = new Keyboard({ lowSpeed, clock: CLOCK });
  let pc, stage = 0, since = 0, ms = 0;
  const { output, errors } = simulate(elf, kb, {
    pin: 12,
    limit: 5,
    done: () => false,
    setup: (mcu, finish) => {
      pc = new Computer(mcu);
      return () => {
        ms++;
        if (stage === 0 && kb.leds !== null && pc.configured) {
          for (const c of 'ab1289019z') { kb.report(0, code(c)); kb.report(0); }
          kb.report(2, code('1')); // Shift+1 is a symbol
          kb.report(0);
          stage = 1;
        } else if (stage === 1 && !kb.loop.length) {
          pc.setLeds(1);
          stage = 2;
          since = ms;
        } else if (stage === 2 && ms - since > 30) {
          kb.report(0, 0x61); // 9 in the keypad, with Num Lock
          kb.report(0);
          kb.report(0, code('q')); // held while the keyboard is unplugged
          stage = 3;
        } else if (stage === 3 && pc.text.endsWith('q')) {
          kb.attached = false;
          stage = 4;
          since = ms;
        } else if (stage === 4 && ms - since > 150) finish();
      };
    },
  });
  const want = 'ab239101210z<1>10q';
  if (pc.text !== want) errors.push(`typed ${pc.text}, want ${want}`);
  if (!kb.boot) errors.push('boot protocol not selected');
  if (kb.leds !== 1) errors.push(`keyboard LEDs: ${kb.leds}`);
  if (pc.lastReport?.some((b) => b)) errors.push('keys left pressed: ' + pc.lastReport);
  console.log(`${errors.length ? 'FAIL' : 'ok  '} keyboard at ${lowSpeed ? 'low' : 'full'} speed: ab1289019z typed ${pc.text}`);
  if (errors.length) { failed = true; console.log(output, errors.slice(0, 12).join('\n')); }
}
process.exit(failed ? 1 : 0);
