const KECCAK_ROUNDS = 24;
const MASK_64 = 0xffffffffffffffffn;

const ROUND_CONSTANTS = [
  0x0000000000000001n,
  0x0000000000008082n,
  0x800000000000808an,
  0x8000000080008000n,
  0x000000000000808bn,
  0x0000000080000001n,
  0x8000000080008081n,
  0x8000000000008009n,
  0x000000000000008an,
  0x0000000000000088n,
  0x0000000080008009n,
  0x000000008000000an,
  0x000000008000808bn,
  0x800000000000008bn,
  0x8000000000008089n,
  0x8000000000008003n,
  0x8000000000008002n,
  0x8000000000000080n,
  0x000000000000800an,
  0x800000008000000an,
  0x8000000080008081n,
  0x8000000000008080n,
  0x0000000080000001n,
  0x8000000080008008n,
] as const;

const ROTATION_OFFSETS = [
  0, 1, 62, 28, 27, 36, 44, 6, 55, 20, 3, 10, 43, 25, 39, 41, 45, 15, 21, 8,
  18, 2, 61, 56, 14,
] as const;

const PI_INDICES = [
  0, 10, 20, 5, 15, 16, 1, 11, 21, 6, 7, 17, 2, 12, 22, 23, 8, 18, 3, 13, 14,
  24, 9, 19, 4,
] as const;

function rotl64(x: bigint, n: number): bigint {
  if (n === 0) return x;
  const shift = BigInt(n);
  return ((x << shift) | (x >> (64n - shift))) & MASK_64;
}

function keccakF1600(state: BigInt64Array | bigint[]) {
  const c = Array.from({ length: 5 }, () => 0n);
  const d = Array.from({ length: 5 }, () => 0n);
  const b = Array.from({ length: 25 }, () => 0n);

  for (let round = 0; round < KECCAK_ROUNDS; round++) {
    for (let x = 0; x < 5; x++) {
      c[x] =
        state[x] ^
        state[x + 5] ^
        state[x + 10] ^
        state[x + 15] ^
        state[x + 20];
    }
    for (let x = 0; x < 5; x++) {
      d[x] = c[(x + 4) % 5] ^ rotl64(c[(x + 1) % 5], 1);
      for (let y = 0; y < 25; y += 5) {
        state[x + y] ^= d[x];
      }
    }
    for (let i = 0; i < 25; i++) {
      b[PI_INDICES[i]] = rotl64(state[i], ROTATION_OFFSETS[i]);
    }
    for (let y = 0; y < 25; y += 5) {
      for (let x = 0; x < 5; x++) {
        state[y + x] =
          b[y + x] ^ (~b[y + ((x + 1) % 5)] & b[y + ((x + 2) % 5)]);
      }
    }
    state[0] ^= ROUND_CONSTANTS[round];
  }
}

export function sha3_256Bytes(input: Uint8Array): Uint8Array {
  const rate = 136;
  const state = Array.from({ length: 25 }, () => 0n);

  let offset = 0;
  while (offset + rate <= input.length) {
    for (let i = 0; i < rate / 8; i++) {
      const base = offset + i * 8;
      let lane = 0n;
      for (let j = 0; j < 8; j++) {
        lane |= BigInt(input[base + j]) << BigInt(j * 8);
      }
      state[i] ^= lane;
    }
    keccakF1600(state);
    offset += rate;
  }

  const block = new Uint8Array(rate);
  block.set(input.subarray(offset));
  block[input.length - offset] ^= 0x06;
  block[rate - 1] ^= 0x80;

  for (let i = 0; i < rate / 8; i++) {
    const base = i * 8;
    let lane = 0n;
    for (let j = 0; j < 8; j++) {
      lane |= BigInt(block[base + j]) << BigInt(j * 8);
    }
    state[i] ^= lane;
  }
  keccakF1600(state);

  const out = new Uint8Array(32);
  for (let i = 0; i < 4; i++) {
    const lane = state[i];
    for (let j = 0; j < 8; j++) {
      out[i * 8 + j] = Number((lane >> BigInt(j * 8)) & 0xffn);
    }
  }
  return out;
}

function hasLeadingZeroHexDigits(digest: Uint8Array, hexDigits: number) {
  const fullBytes = Math.floor(hexDigits / 2);
  for (let i = 0; i < fullBytes; i++) {
    if (digest[i] !== 0) return false;
  }
  if (hexDigits % 2 === 1 && (digest[fullBytes] & 0xf0) !== 0) {
    return false;
  }
  return true;
}

function formatUtcTimestamp(date: Date) {
  const pad = (n: number) => String(n).padStart(2, '0');
  return (
    String(date.getUTCFullYear()) +
    pad(date.getUTCMonth() + 1) +
    pad(date.getUTCDate()) +
    pad(date.getUTCHours()) +
    pad(date.getUTCMinutes()) +
    pad(date.getUTCSeconds())
  );
}

function randomSalt(length = 16) {
  const alphabet =
    'abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789';
  const bytes = crypto.getRandomValues(new Uint8Array(length));
  let out = '';
  for (let i = 0; i < length; i++) {
    out += alphabet[bytes[i] % alphabet.length];
  }
  return out;
}

export async function mintHashcashStamp(
  resource: string,
  bits = 20
): Promise<string> {
  const encoder = new TextEncoder();
  const ts = formatUtcTimestamp(new Date());
  const prefix = `1:${bits}:${ts}:${resource}::${randomSalt()}:`;
  const hexDigits = Math.ceil(bits / 4);

  let counter = 0;
  while (true) {
    const candidate = prefix + counter.toString(16);
    const digest = sha3_256Bytes(encoder.encode(candidate));
    if (hasLeadingZeroHexDigits(digest, hexDigits)) {
      return candidate;
    }
    counter++;
    if (counter % 2048 === 0) {
      await new Promise<void>(resolve => setTimeout(resolve, 0));
    }
  }
}
