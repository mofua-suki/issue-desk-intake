import { mkdir, open, readFile, rename, unlink } from 'node:fs/promises';
import path from 'node:path';
import { randomUUID } from 'node:crypto';

export class Store {
  constructor(directory) {
    this.directory = directory;
    this.queues = new Map();
  }
  async run(id, fn) {
    const previous = this.queues.get(id) || Promise.resolve();
    let release;
    const current = new Promise((resolve) => {
      release = resolve;
    });
    this.queues.set(id, current);
    await previous;
    try {
      return await fn();
    } finally {
      release();
      if (this.queues.get(id) === current) this.queues.delete(id);
    }
  }
  async lock(id, fn) {
    await mkdir(this.directory, { recursive: true, mode: 0o700 });
    const lock = path.join(this.directory, `${id}.lock`);
    let file;
    try {
      file = await open(lock, 'wx', 0o600);
    } catch (error) {
      if (error.code === 'EEXIST') return { status: 409 };
      throw error;
    }
    try {
      return await fn();
    } finally {
      await file.close();
      await unlink(lock);
    }
  }
  async read(id) {
    if (!/^[0-9a-f-]{36}$/.test(id)) return null;
    try {
      return JSON.parse(
        await readFile(path.join(this.directory, `${id}.json`), 'utf8'),
      );
    } catch (error) {
      if (error.code === 'ENOENT') return null;
      throw error;
    }
  }
  async write(record) {
    await mkdir(this.directory, { recursive: true, mode: 0o700 });
    const target = path.join(this.directory, `${record.id}.json`);
    const temp = path.join(this.directory, `.${randomUUID()}.tmp`);
    const file = await open(temp, 'wx', 0o600);
    try {
      await file.writeFile(JSON.stringify(record));
      await file.sync();
    } finally {
      await file.close();
    }
    await rename(temp, target);
    const directory = await open(this.directory, 'r');
    try {
      await directory.sync();
    } finally {
      await directory.close();
    }
  }
}
