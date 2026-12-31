// Cycle-accurate model of a PIO block, limited to the features that the USB
// programs use. The one in rp2040js ignores clock dividers and delays.
import { BasePeripheral } from 'rp2040js';

const TX_STALL = 24;

class Machine {
  constructor(pio, index) {
    this.pio = pio;
    this.index = index;
    this.enabled = false;
    this.clkdiv = 1 << 16;
    this.execctrl = 0x1f << 12;
    this.shiftctrl = 3 << 18;
    this.pinctrl = 5 << 26;
    this.tx = [];
    this.rx = [];
    this.x = this.y = this.isr = this.osr = this.pc = 0;
    this.phase = 0;
    this.restart();
  }
  restart() {
    this.isr = 0;
    this.isrCount = 0;
    this.osrCount = 32;
    this.delay = 0;
    this.stalled = false;
    this.irqWait = false;
    this.exec = null;
  }
  get txDepth() { return this.shiftctrl & (1 << 30) ? 8 : this.shiftctrl & (1 << 31) ? 0 : 4; }
  get rxDepth() { return this.shiftctrl & (1 << 31) ? 8 : this.shiftctrl & (1 << 30) ? 0 : 4; }
  updateDREQ() {
    const { dma } = this.pio.rp2040;
    const base = this.pio.index * 8 + this.index;
    if (this.tx.length < this.txDepth) dma.setDREQ(base); else dma.clearDREQ(base);
    if (this.rx.length) dma.setDREQ(base + 4); else dma.clearDREQ(base + 4);
  }
  clock() {
    // Fractional dividers are not used by this driver.
    const div = this.clkdiv >>> 16;
    if (++this.phase < div) return;
    this.phase = 0;
    this.tick();
  }
  refill() {
    const threshold = (this.shiftctrl >>> 25) & 31 || 32;
    if (this.shiftctrl & (1 << 17) && this.osrCount >= threshold && this.tx.length) {
      this.osr = this.tx.shift();
      this.osrCount = 0;
      this.updateDREQ();
    }
    return this.osrCount < threshold;
  }
  tick() {
    if (this.exec === null && this.delay > 0) {
      this.delay--;
      this.refill();
      return;
    }
    const forced = this.exec !== null;
    const op = forced ? this.exec : this.pio.mem[this.pc];
    if (forced) this.irqWait = false;
    this.exec = null;
    this.run(op, forced);
  }
  run(op, forced) {
    const { pio } = this;
    const sideBits = this.pinctrl >>> 29;
    const field = (op >> 8) & 31;
    const delay = field & ((1 << (5 - sideBits)) - 1);
    if (sideBits) pio.drive(field >> (5 - sideBits), (this.pinctrl >> 10) & 31, sideBits, false);
    let next = this.pc === ((this.execctrl >> 12) & 31) ? (this.execctrl >> 7) & 31 : (this.pc + 1) & 31;
    if (forced) next = this.pc;
    let stall = false;
    const arg = (op >> 5) & 7;
    const low = op & 31;
    const kind = op >> 13;
    if (kind !== 3) this.refill();
    switch (kind) {
      case 0: { // jmp
        const take = [
          () => true, () => this.x === 0, () => this.x-- !== 0, () => this.y === 0,
          () => this.y-- !== 0, () => this.x !== this.y,
          () => pio.input((this.execctrl >> 24) & 31),
        ][arg]();
        this.x >>>= 0;
        this.y >>>= 0;
        if (take) next = low;
        break;
      }
      case 1: { // wait, only for IRQ flags
        if ((arg & 3) !== 2) throw new Error('unsupported wait');
        const set = !!(pio.flags & (1 << (low & 7)));
        if (set !== !!(arg & 4)) stall = true;
        else if (set) pio.clearFlags |= 1 << (low & 7);
        break;
      }
      case 2: { // in
        const value = arg === 0 ? +pio.input((this.pinctrl >> 15) & 31) : arg === 3 ? 0 : arg === 7 ? this.osr : NaN;
        if (low !== 1 || Number.isNaN(value)) throw new Error('unsupported in');
        const threshold = (this.shiftctrl >>> 20) & 31 || 32;
        if (this.shiftctrl & (1 << 18)) this.isr = ((this.isr >>> 1) | ((value & 1) << 31)) >>> 0;
        else this.isr = ((this.isr << 1) | (value & 1)) >>> 0;
        this.isrCount++;
        if (this.shiftctrl & (1 << 16) && this.isrCount >= threshold) {
          if (this.rx.length >= this.rxDepth) pio.errors.push('RX FIFO overflow');
          else this.rx.push(this.isr);
          this.isr = this.isrCount = 0;
          this.updateDREQ();
        }
        break;
      }
      case 3: { // out
        if (!this.refill()) {
          stall = true;
          pio.fdebug |= 1 << (TX_STALL + this.index);
          break;
        }
        if (arg !== 5 || this.shiftctrl & (1 << 19)) throw new Error('unsupported out');
        next = this.osr >>> (32 - low);
        this.osr = (this.osr << low) >>> 0;
        this.osrCount += low;
        this.refill();
        break;
      }
      case 5: { // mov
        const src = { 1: this.x, 3: 0, 6: this.isr }[op & 7];
        if (src === undefined) throw new Error('unsupported mov');
        const value = ((op >> 3) & 3 ? ~src : src) >>> 0;
        if (arg === 1) this.x = value;
        else if (arg === 6) [this.isr, this.isrCount] = [value, 0];
        else if (arg === 7) [this.osr, this.osrCount] = [value, 0];
        else throw new Error('unsupported mov');
        break;
      }
      case 6: { // irq
        const flag = 1 << (low & 7);
        if (op & 0x40) pio.clearFlags |= flag;
        else if (this.irqWait) stall = !!(pio.flags & flag);
        else {
          pio.setFlags |= flag;
          stall = !!(op & 0x20);
        }
        this.irqWait = stall;
        break;
      }
      case 7: // set
        if (arg === 1) this.x = low;
        else if (arg === 2) this.y = low;
        else if (arg === 0 || arg === 4) pio.drive(low, (this.pinctrl >> 5) & 31, (this.pinctrl >> 26) & 7, arg === 4);
        break;
      default:
        throw new Error('unsupported instruction ' + op.toString(16));
    }
    this.stalled = stall;
    if (stall) return;
    this.pc = next;
    this.delay = delay;
  }
}

export class PIO extends BasePeripheral {
  constructor(rp2040, index) {
    super(rp2040, 'PIO' + index);
    this.index = index;
    this.mem = new Uint16Array(32);
    this.flags = this.setFlags = this.clearFlags = 0;
    this.fdebug = 0;
    this.pinValues = this.pinDirections = 0; // used by the GPIO model
    this.sync = [0, 0]; // input synchronizers
    this.errors = [];
    this.machines = [0, 1, 2, 3].map((i) => new Machine(this, i));
  }
  input(pin) { return !!((this.sync[0] >> pin) & 1); }
  drive(value, base, count, dirs) {
    const mask = ((1 << count) - 1) << base;
    const key = dirs ? 'pinDirections' : 'pinValues';
    this[key] = (this[key] & ~mask) | ((value << base) & mask);
  }
  // step advances one system clock. inputs are the pins after INOVER.
  step(inputs) {
    this.setFlags = this.clearFlags = 0;
    for (const m of this.machines) if (m.enabled) m.clock();
    this.flags = (this.flags & ~this.clearFlags) | this.setFlags;
    this.sync[0] = this.sync[1];
    this.sync[1] = inputs;
  }
  get quiet() {
    return this.machines.every((m) => !m.enabled || (m.stalled && m.exec === null));
  }
  readUint32(offset) {
    if (offset >= 0xc8 && offset < 0x128) {
      const m = this.machines[Math.floor((offset - 0xc8) / 24)];
      return [m.clkdiv, m.execctrl, m.shiftctrl, m.pc, this.mem[m.pc], m.pinctrl][((offset - 0xc8) % 24) / 4] >>> 0;
    }
    const all = (f) => this.machines.reduce((v, m, i) => v | f(m, i), 0) >>> 0;
    if (offset >= 0x20 && offset < 0x30) {
      const m = this.machines[(offset - 0x20) / 4];
      if (!m.rx.length) this.errors.push('read of an empty RX FIFO');
      const v = m.rx.shift() ?? 0;
      m.updateDREQ();
      return v;
    }
    switch (offset) {
      case 0x00: return all((m, i) => (m.enabled ? 1 << i : 0));
      case 0x04: return all((m, i) =>
        ((m.rx.length >= m.rxDepth ? 1 : 0) | (m.rx.length ? 0 : 1 << 8) |
         (m.tx.length >= m.txDepth ? 1 << 16 : 0) | (m.tx.length ? 0 : 1 << 24)) << i);
      case 0x08: return this.fdebug >>> 0;
      case 0x0c: return all((m, i) => (m.tx.length | (m.rx.length << 4)) << (8 * i));
      case 0x30: return this.flags;
    }
    return super.readUint32(offset);
  }
  writeUint32(offset, value) {
    const raw = this.rawWriteValue;
    if (offset >= 0x48 && offset < 0xc8) {
      this.mem[(offset - 0x48) / 4] = value;
      return;
    }
    if (offset >= 0xc8 && offset < 0x128) {
      const m = this.machines[Math.floor((offset - 0xc8) / 24)];
      switch (((offset - 0xc8) % 24) / 4) {
        case 0: m.clkdiv = value >>> 0; break;
        case 1: m.execctrl = value; break;
        case 2:
          if ((m.shiftctrl ^ value) & 0xc0000000) m.tx = [], m.rx = [];
          m.shiftctrl = value;
          m.updateDREQ();
          break;
        case 4:
          m.irqWait = false;
          if (m.enabled) m.exec = value & 0xffff;
          else m.run(value & 0xffff, true);
          break;
        case 5: m.pinctrl = value; break;
      }
      return;
    }
    if (offset >= 0x10 && offset < 0x20) {
      const m = this.machines[(offset - 0x10) / 4];
      if (m.tx.length >= m.txDepth) this.errors.push('TX FIFO overflow');
      else m.tx.push(value >>> 0);
      m.updateDREQ();
      return;
    }
    switch (offset) {
      case 0x00:
        this.machines.forEach((m, i) => {
          m.enabled = !!(value & (1 << i));
          if (raw & (1 << (4 + i))) m.restart();
          if (raw & (1 << (8 + i))) m.phase = 0;
        });
        return;
      case 0x08: this.fdebug &= ~raw; return;
      case 0x30: this.flags &= ~raw; return;
    }
    super.writeUint32(offset, value);
  }
}
