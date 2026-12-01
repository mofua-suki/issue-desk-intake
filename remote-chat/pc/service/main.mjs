import { readFile } from 'node:fs/promises';
import process from 'node:process';
import console from 'node:console';
import { createService } from './server.mjs';

try {
  const config = JSON.parse(await readFile(process.argv[2], 'utf8'));
  if (
    typeof config.host !== 'string' ||
    !config.host ||
    !Number.isInteger(config.port) ||
    config.port < 1 ||
    config.port > 65535
  )
    throw new Error('Invalid listen address');
  const tls = Object.fromEntries(
    await Promise.all(
      ['key', 'cert', 'ca'].map(async (key) => [
        key,
        await readFile(config.tls[key]),
      ]),
    ),
  );
  const server = await createService({ ...config, tls });
  server.listen(config.port, config.host);
  server.on('error', () => {
    console.error('Service failed');
    process.exitCode = 1;
  });
} catch {
  console.error('Service configuration or Codex version invalid');
  process.exitCode = 1;
}
