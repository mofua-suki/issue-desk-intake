import fs from 'node:fs';

// ssh-keygenで作成されたEd25519ユーザー証明書からSSH文字列を境界検査付きで読む。
try {
  const [policyFile, host, certFile] = process.argv.slice(2);
  const policy = JSON.parse(fs.readFileSync(policyFile, 'utf8'));
  if (!Object.hasOwn(policy.hosts, host)) throw new Error('unknown host');
  const mode = policy.hosts[host].connectionMode;
  if (mode === undefined || mode === '') {
    process.stdout.write('/bin/false');
  } else {
    if (mode !== 'tailscale-ssh') throw new Error('unknown mode');
    const text = fs.readFileSync(certFile, 'utf8').trim();
    const fields = text.split(/\s+/);
    const type = 'ssh-ed25519-cert-v01@openssh.com';
    if (fields[0] !== type || !/^[A-Za-z0-9+/]+={0,2}$/.test(fields[1] || ''))
      throw new Error('invalid certificate');
    const data = Buffer.from(fields[1], 'base64');
    if (data.toString('base64') !== fields[1])
      throw new Error('invalid base64');
    let pos = 0;
    function take(n: number) {
      if (n < 0 || n > data.length - pos)
        throw new Error('truncated certificate');
      const v = data.subarray(pos, pos + n);
      pos += n;
      return v;
    }
    function string() {
      const n = take(4).readUInt32BE();
      return take(n);
    }
    if (string().toString() !== type) throw new Error('invalid type');
    string(); // nonce
    if (string().length !== 32) throw new Error('invalid public key');
    take(8);
    if (take(4).readUInt32BE() !== 1) throw new Error('not user certificate');
    string(); // identity
    const principals = string();
    for (let i = 0; i < principals.length; ) {
      if (i + 4 > principals.length) throw new Error('invalid principals');
      const n = principals.readUInt32BE(i);
      i += 4;
      if (n > principals.length - i) throw new Error('invalid principals');
      i += n;
    }
    const after = take(8).readBigUInt64BE();
    const before = take(8).readBigUInt64BE();
    const now = BigInt(Math.floor(Date.now() / 1000));
    if (now < after || now >= before || before <= after)
      throw new Error('expired certificate');
    const options = string();
    const extensions = string();
    string(); // reserved
    const signatureKey = string();
    const signature = string();
    function sequence(value: Buffer, pairs: boolean) {
      let offset = 0;
      let count = 0;
      while (offset < value.length) {
        if (offset + 4 > value.length) throw new Error('invalid field');
        const n = value.readUInt32BE(offset);
        offset += 4;
        if (n > value.length - offset) throw new Error('invalid field');
        offset += n;
        count++;
      }
      if (pairs && count % 2 !== 0) throw new Error('invalid pairs');
      return count;
    }
    sequence(extensions, true);
    if (sequence(signatureKey, false) < 2 || sequence(signature, false) !== 2)
      throw new Error('invalid signature fields');
    if (pos !== data.length) throw new Error('trailing data');
    let offset = 0;
    function optionString() {
      if (offset + 4 > options.length) throw new Error('truncated option');
      const n = options.readUInt32BE(offset);
      offset += 4;
      if (n > options.length - offset) throw new Error('truncated option');
      const v = options.subarray(offset, offset + n);
      offset += n;
      return v;
    }
    let command: Buffer | undefined;
    while (offset < options.length) {
      const name = optionString().toString();
      const value = optionString();
      if (name === 'force-command') {
        if (
          command ||
          value.length < 4 ||
          value.readUInt32BE(0) !== value.length - 4
        )
          throw new Error('invalid command');
        command = value.subarray(4);
      }
    }
    if (
      !command?.length ||
      command.includes(0) ||
      command.includes(10) ||
      command.includes(13)
    )
      throw new Error('missing command');
    const decoded = new TextDecoder('utf-8', { fatal: true }).decode(command);
    process.stdout.write(decoded);
  }
} catch {
  process.exitCode = 1;
}
