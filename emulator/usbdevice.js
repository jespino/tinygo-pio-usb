// A USB device connected to two pins. It decodes the waveform of the host,
// checks its timing, and answers with its own waveform.

const PID = { OUT: 1, IN: 9, SOF: 5, SETUP: 13, DATA0: 3, DATA1: 11, ACK: 2, NAK: 10, STALL: 14 };

function crc(bits, init, poly) {
  let c = init;
  for (const b of bits) c = (c ^ b) & 1 ? (c >> 1) ^ poly : c >> 1;
  return c;
}
const toBits = (bytes) => bytes.flatMap((b) => [0, 1, 2, 3, 4, 5, 6, 7].map((i) => (b >> i) & 1));
const crc16 = (bytes) => crc(toBits(bytes), 0xffff, 0xa001) ^ 0xffff;

export class USBDevice {
  constructor(options) {
    Object.assign(this, {
      lowSpeed: false,
      clock: 192e6,
      delay: 3, // bits before an answer
      ppm: 0, // clock error of the device
      naks: 0, // NAKs before each good answer
      loseAcks: 0, // number of host ACKs to ignore, except in endpoint 0
      corrupt: 0, // number of data packets to send with a wrong CRC
      ignore: 0, // number of tokens to ignore
    }, options);
    this.bit = this.clock / (this.lowSpeed ? 1.5e6 : 12e6);
    this.maxPacket = this.lowSpeed ? 8 : 64;
    this.attached = true;
    this.errors = [];
    this.stats = { frames: 0, minAck: Infinity, maxAck: 0, packets: 0, naks: 0 };
    this.now = 0;
    this.line = 'J';
    this.since = 0;
    this.runs = null; // runs of the packet being received
    this.wave = null; // waveform being sent
    this.lastFrame = 0;
    this.reset();
    this.descriptors = this.makeDescriptors();
  }

  makeDescriptors() {
    const type = this.lowSpeed ? 3 : 2;
    const size = this.maxPacket;
    return {
      1: [18, 1, 0, 2, 0, 0, 0, size, 0x34, 0x12, 0x78, 0x56, 0, 1, 1, 0, 0, 1],
      2: [9, 2, 32, 0, 1, 1, 0, 0x80, 50, 9, 4, 0, 0, 2, 255, 0, 0, 0,
        7, 5, 0x81, type, size, 0, 1, 7, 5, 0x01, type, size, 0, 1],
      3: null,
    };
  }
  reset() {
    this.address = 0;
    this.config = 0;
    this.toggleIn = this.toggleOut = 0;
    this.loop = [];
    this.token = null;
    this.waitingAck = null;
    this.control = null;
    this.nakCount = 0;
    this.resend = 0;
  }
  error(msg) { this.errors.push(`${(this.now / this.clock * 1e3).toFixed(4)} ms: ${msg}`); }

  // step advances one clock. host is the state that the host drives, or null.
  // It returns the state of the bus.
  step(host) {
    this.now++;
    let own = null;
    if (this.wave) {
      if (this.now >= this.wave.end) {
        this.wave.i++;
        const next = this.wave.runs[this.wave.i];
        if (next) {
          if (next[0] === 'J' && this.wave.runs[this.wave.i - 1][0] === '0') this.wave.eop = this.now;
          this.wave.end += next[1] * this.bit * (1 + this.ppm / 1e6);
        } else {
          this.waitingAck = this.wave.onAck && { from: this.wave.eop, done: this.wave.onAck, ep: this.wave.ep };
          this.wave = null;
        }
      }
      if (this.wave && this.wave.i >= 0) own = this.wave.runs[this.wave.i][0];
    }
    if (own && host) this.error('bus contention');
    const line = host ?? own ?? (this.attached ? 'J' : '0');
    if (line !== this.line) {
      if (!own && this.attached) this.edge(this.line, line, this.now - this.since);
      this.line = line;
      this.since = this.now;
    }
    if (this.waitingAck && !this.runs && this.now - this.waitingAck.from > 18 * this.bit) {
      this.stats.missedAcks = (this.stats.missedAcks ?? 0) + 1;
      this.waitingAck = null;
    }
    return line;
  }
  get idle() { return !this.wave && !this.waitingAck && this.line === 'J' && !this.runs; }

  edge(from, to, duration) {
    const bits = duration / this.bit;
    if (from === '0') {
      if (bits > 30) {
        this.reset();
        this.stats.resets = (this.stats.resets ?? 0) + 1;
        if (bits * this.bit < this.clock * 0.01) this.error('reset shorter than 10 ms');
      } else {
        if (Math.abs(bits - 2) > 0.3) this.error(`end of packet of ${bits.toFixed(2)} bits`);
        if (to !== 'J') this.error('end of packet without J');
        if (this.runs) this.received(this.runs);
        else this.frame();
      }
      this.runs = null;
      return;
    }
    if (!this.runs) {
      if (from !== 'J') return this.error('packet starts from ' + from);
      if (to === '0') return; // low-speed keep alive, or a reset
      this.runs = [];
      if (this.waitingAck) this.waitingAck.gap = (this.now - this.waitingAck.from) / this.bit;
      return;
    }
    if (Math.abs(bits - Math.round(bits)) > 0.1) this.error(`run of ${bits.toFixed(2)} bits`);
    this.runs.push(Math.round(bits));
  }
  frame() {
    const ms = ((this.now - this.lastFrame) / this.clock) * 1e3;
    if (this.stats.frames && this.stats.resets === this.frameResets && Math.abs(ms - 1) > 0.3) {
      this.error(`frame of ${ms.toFixed(3)} ms`);
    }
    this.frameResets = this.stats.resets;
    this.lastFrame = this.now;
    this.stats.frames++;
  }

  received(runs) {
    this.stats.packets++;
    const bits = [];
    let ones = 0;
    for (const n of runs) {
      if (ones !== 6) bits.push(0); // otherwise it is a stuffed bit
      if (n > 7) return this.error('bit stuffing');
      for (let i = 1; i < n; i++) bits.push(1);
      ones = n - 1;
    }
    if (bits.length % 8) return this.error(`packet of ${bits.length} bits`);
    const bytes = [];
    for (let i = 0; i < bits.length; i += 8) bytes.push(bits.slice(i, i + 8).reduce((v, b, j) => v | (b << j), 0));
    if (bytes[0] !== 0x80) return this.error('bad SYNC');
    const pid = bytes[1] & 15;
    if ((bytes[1] >> 4 ^ 15) !== pid) return this.error('bad PID');

    const ack = this.waitingAck;
    this.waitingAck = null;
    if (ack) {
      if (pid !== PID.ACK || bytes.length !== 2) return this.error('expected an ACK, got PID ' + pid);
      this.stats.minAck = Math.min(this.stats.minAck, ack.gap);
      this.stats.maxAck = Math.max(this.stats.maxAck, ack.gap);
      if (ack.gap < 2 || ack.gap > 7.5) this.error(`ACK after ${ack.gap.toFixed(2)} bits`);
      if (ack.ep !== 0 && this.loseAcks > 0) this.loseAcks--;
      else ack.done();
      return;
    }
    if ([PID.OUT, PID.IN, PID.SETUP, PID.SOF].includes(pid)) {
      if (bytes.length !== 4) return this.error('token length');
      const value = bytes[2] | ((bytes[3] & 7) << 8);
      if ((crc(toBits([bytes[2], bytes[3]]).slice(0, 11), 0x1f, 0x14) ^ 0x1f) !== bytes[3] >> 3) return this.error('CRC5');
      if (pid === PID.SOF) {
        if (this.lastSOF !== undefined && ((this.lastSOF + 1) & 0x7ff) !== value) this.error('frame number');
        this.lastSOF = value;
        return this.frame();
      }
      this.token = null;
      if ((value & 127) !== this.address || this.ignored(pid)) return;
      const ep = value >> 7;
      if (pid === PID.IN) this.sendData(ep);
      else this.token = { pid, ep };
      return;
    }
    if (pid !== PID.DATA0 && pid !== PID.DATA1) return this.error('unexpected PID ' + pid);
    const data = bytes.slice(2, -2);
    if (crc16(data) !== (bytes.at(-2) | (bytes.at(-1) << 8))) return this.error('CRC16');
    if (!this.token) return;
    const { pid: kind, ep } = this.token;
    this.token = null;
    if (kind === PID.SETUP) this.onSetup(data, pid);
    else this.onOut(ep, data, pid === PID.DATA1 ? 1 : 0);
  }
  ignored() {
    if (this.ignore > 0) { this.ignore--; return true; }
    return false;
  }
  nak() {
    if (this.nakCount++ < this.naks) { this.stats.naks++; this.handshake(PID.NAK); return true; }
    this.nakCount = 0;
    return false;
  }

  onSetup(s, pid) {
    if (s.length !== 8 || pid !== PID.DATA0) return this.error('bad SETUP');
    this.nakCount = 0;
    const c = (this.control = { in: !!(s[0] & 0x80), data: [], toggle: 1, stall: false });
    if (s[0] === 0x80 && s[1] === 6) {
      const d = s[3] === 3 ? (s[2] === 0 ? [4, 3, 9, 4] : [10, 3, 80, 0, 73, 0, 79, 0, 33, 0]) : this.descriptors[s[3]];
      if (d) c.data = d.slice(0, s[6] | (s[7] << 8));
      else c.stall = true;
    } else if (s[0] === 0 && s[1] === 5) c.after = () => { this.address = s[2]; };
    else if (s[0] === 0 && s[1] === 9) { this.config = s[2]; this.toggleIn = this.toggleOut = 0; }
    else if (this.classRequest?.(s, c)) c.length = c.in ? 0 : s[6] | (s[7] << 8);
    else c.stall = true;
    this.handshake(PID.ACK);
  }
  onOut(ep, data, toggle) {
    if (ep === 0) {
      const c = this.control;
      if (c?.length && !c.stall) { // data stage
        if (this.nak()) return;
        if (toggle === c.toggle) {
          c.toggle ^= 1;
          c.data.push(...data);
          if (c.data.length >= c.length) {
            c.onData?.(c.data);
            c.data = [];
            c.length = 0;
            c.toggle = 1;
          }
        }
        return this.handshake(PID.ACK);
      }
      if (!this.control?.in || data.length) return this.handshake(PID.STALL);
      return this.nak() || this.handshake(PID.ACK);
    }
    if (ep !== 1 || !this.config) return;
    if (this.nak()) return;
    if (toggle === this.toggleOut) {
      this.toggleOut ^= 1;
      this.loop.push(...data);
    }
    this.handshake(PID.ACK);
  }
  sendData(ep) {
    if (ep === 0) {
      const c = this.control;
      if (!c || c.stall) return this.handshake(PID.STALL);
      if (this.nak()) return;
      const part = c.data.slice(0, this.maxPacket);
      return this.data(part, c.toggle, () => {
        c.toggle ^= 1;
        c.data = c.data.slice(part.length);
        c.after?.();
      }, 0);
    }
    if (ep !== 1 || !this.config) return;
    if (this.nak()) return;
    if (!this.loop.length) return this.handshake(PID.NAK);
    const n = this.resend || Math.min(this.loop.length, this.maxPacket);
    this.resend = n;
    this.data(this.loop.slice(0, n), this.toggleIn, () => {
      this.toggleIn ^= 1;
      this.loop.splice(0, n);
      this.resend = 0;
    });
  }
  handshake(pid) { this.send([pid | ((pid ^ 15) << 4)]); return true; }
  data(bytes, toggle, onAck, ep) {
    let c = crc16(bytes);
    if (this.corrupt > 0) { this.corrupt--; c ^= 0x100; }
    this.send([toggle ? 0x4b : 0xc3, ...bytes, c & 255, c >> 8], onAck, ep);
  }
  send(bytes, onAck, ep) {
    const runs = [];
    let state = 'J', ones = 0;
    const push = (s) => {
      if (runs.length && runs.at(-1)[0] === s) runs.at(-1)[1]++;
      else runs.push([s, 1]);
    };
    const zero = () => { state = state === 'J' ? 'K' : 'J'; push(state); ones = 0; };
    for (const b of toBits([0x80, ...bytes])) {
      if (!b) { zero(); continue; }
      push(state);
      if (++ones === 6) zero();
    }
    runs.push(['0', 2], ['J', 1]);
    this.wave = { runs, i: -1, end: this.now + this.delay * this.bit, onAck, ep };
  }
}
