import {mkdirSync, readFileSync, writeFileSync} from 'node:fs';

// Original, deterministic sound design; no samples or external audio assets.
const {fps, scenes, beats} = JSON.parse(readFileSync(new URL('../src/timing.json', import.meta.url), 'utf8'));
const rate = 48000;
const mix = new Float32Array(Math.round(scenes.at(-1) / fps * rate));
const tau = 2 * Math.PI;
let seed = 31337;
const noise = () => {
  seed = (Math.imul(1664525, seed) + 1013904223) >>> 0;
  return seed / 2147483648 - 1;
};
function tone(frame, duration, from, to, amp, grit = 0) {
  const start = Math.round(frame / fps * rate);
  let phase = 0;
  for (let n = 0; n < duration * rate && start + n < mix.length; n++) {
    const t = n / rate;
    phase += tau * (from * (to / from) ** (t / duration)) / rate;
    const envelope = Math.min(1, t / 0.012) * Math.max(0, 1 - t / duration) ** 2;
    mix[start + n] += amp * envelope * (Math.sin(phase) + 0.11 * Math.sin(phase * 2.01) + grit * noise());
  }
}
function swish(frame) {
  const start = Math.round(frame / fps * rate);
  let smooth = 0;
  for (let n = 0; n < rate * 0.29; n++) {
    const t = n / (rate * 0.29);
    smooth = smooth * 0.87 + noise() * 0.13;
    mix[start + n] += 0.15 * Math.sin(Math.PI * t) ** 3 * smooth;
  }
  tone(frame + 4, 0.22, 120, 47, 0.15, 0.08);
}
// A quiet pulse keeps the edits in time and makes space for the main impacts.
for (let frame = 0; frame < beats.resolve; frame += 15) {
  tone(frame, 0.19, 73, 48, frame % 30 === 0 ? 0.12 : 0.064);
  tone(frame + 8, 0.066, 1550, 940, 0.015, 0.92);
}
swish(scenes[1] - 4);
swish(scenes[3] - 4);
swish(scenes[4] - 7);
tone(beats.question, 0.34, 158, 51, 0.30, 0.1);
tone(beats.promise, 0.18, 340, 210, 0.12, 0.1);
tone(beats.promise + 9, 0.3, 117, 47, 0.29, 0.1);
tone(scenes[1] + 12, 0.18, 550, 380, 0.12);
tone(beats.send, 0.21, 420, 640, 0.15);
tone(beats.accept, 0.11, 310, 155, 0.15, 0.16);
tone(beats.connected, 0.23, 524, 524, 0.13);
tone(beats.connected + 4, 0.29, 784, 784, 0.12);
for (let i = 0; i < 4; i++) tone(beats.check + i * 3, 0.038, 670 - i * 78, 440 - i * 48, 0.083, 0.28);
tone(beats.result, 0.22, 392, 392, 0.13);
tone(beats.result + 4, 0.33, 587, 587, 0.12);
for (const [i, freq] of [196, 294, 392, 494].entries()) tone(beats.resolve + 2 * i, 0.67 - i * 0.05, freq, freq, 0.13);
const wav = Buffer.alloc(44 + mix.length * 2);
wav.write('RIFF', 0); wav.writeUInt32LE(wav.length - 8, 4);
wav.write('WAVEfmt ', 8); wav.writeUInt32LE(16, 16);
wav.writeUInt16LE(1, 20); wav.writeUInt16LE(1, 22);
wav.writeUInt32LE(rate, 24); wav.writeUInt32LE(rate * 2, 28);
wav.writeUInt16LE(2, 32); wav.writeUInt16LE(16, 34);
wav.write('data', 36); wav.writeUInt32LE(mix.length * 2, 40);
for (let i = 0; i < mix.length; i++) {
  wav.writeInt16LE(Math.round(Math.max(-1, Math.min(1, mix[i])) * 32767), 44 + i * 2);
}
mkdirSync(new URL('../public/', import.meta.url), {recursive: true});
writeFileSync(new URL('../public/soundtrack.wav', import.meta.url), wav);
