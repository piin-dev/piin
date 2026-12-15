// Local ZIP32 bundles keep downloads on the same per-file API as single attachments.
// Store entries uncompressed so the original media blobs can be used directly.
const table = Uint32Array.from({length:256}, (_, n) => {
  for (let i=0; i<8; i++) n = (n >>> 1) ^ ((n & 1) ? 0xedb88320 : 0);
  return n;
});

async function crc32(blob, signal) {
  let crc = -1;
  const stream = blob.stream().getReader();
  try {
    for (;;) {
      signal?.throwIfAborted();
      const {done, value} = await stream.read();
      if (done) return (crc ^ -1) >>> 0;
      for (const byte of value) crc = (crc >>> 8) ^ table[(crc ^ byte) & 255];
    }
  } finally {
    stream.releaseLock();
  }
}

function uniqueName(raw, names) {
  const base = raw.replace(/[<>:"/\\|?*\x00-\x1f]/g, '_').trim().replace(/[. ]+$/g, '') || 'file';
  const dot = base.lastIndexOf('.');
  let name = base;
  for (let i=2; names.has(name.toLowerCase()); i++) {
    name = dot > 0 ? base.slice(0,dot) + ' (' + i + ')' + base.slice(dot) : base + ' (' + i + ')';
  }
  names.add(name.toLowerCase());
  return new TextEncoder().encode(name);
}

export async function bundleFiles(files, getBlob, signal) {
  const parts = [], directory = [], names = new Set();
  let offset = 0, length = 0;
  if (files.length >= 65535) throw new RangeError('ZIP32');
  for (const file of files) {
    signal?.throwIfAborted();
    const blob = await getBlob(file);
    const name = uniqueName(file.filename, names);
    if (name.length > 65535 || offset + length + 76 + 2 * name.length + blob.size >= 0xffffffff) {
      throw new RangeError('ZIP32');
    }
    const stamp = new Date(file.created_at || Date.now());
    const local = new DataView(new ArrayBuffer(30));
    local.setUint32(0, 0x04034b50, true);
    local.setUint16(4, 20, true);
    local.setUint16(6, 0x0800, true); // UTF-8
    local.setUint16(10, stamp.getHours()<<11 | stamp.getMinutes()<<5 | stamp.getSeconds()>>1, true);
    local.setUint16(12, (stamp.getFullYear()-1980)<<9 | (stamp.getMonth()+1)<<5 | stamp.getDate(), true);
    local.setUint32(14, await crc32(blob, signal), true);
    local.setUint32(18, blob.size, true);
    local.setUint32(22, blob.size, true);
    local.setUint16(26, name.length, true);
    const entry = new DataView(new ArrayBuffer(46));
    entry.setUint32(0, 0x02014b50, true);
    entry.setUint16(4, 20, true);
    new Uint8Array(entry.buffer,6,26).set(new Uint8Array(local.buffer,4));
    entry.setUint32(42,offset,true);
    parts.push(local, name, blob);
    directory.push(entry, name);
    length += entry.byteLength + name.length;
    offset += local.byteLength + name.length + blob.size;
  }
  const end = new DataView(new ArrayBuffer(22));
  end.setUint32(0,0x06054b50,true);
  end.setUint16(8,files.length,true);
  end.setUint16(10,files.length,true);
  end.setUint32(12,length,true);
  end.setUint32(16,offset,true);
  return new Blob([...parts,...directory,end],{type:'application/zip'});
}
