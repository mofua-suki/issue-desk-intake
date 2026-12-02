import https from 'node:https';
import { realpath, stat } from 'node:fs/promises';
import path from 'node:path';
import { timingSafeEqual } from 'node:crypto';
import { Buffer } from 'node:buffer';
import { checkVersion, startTurn } from '../codex/session.mjs';
import { Manager } from '../session/manager.mjs';

const ids = ['issue-desk-intake', 'demo-image-generator'];

export async function createService({
  tls,
  allowedAddresses,
  token,
  projects,
  command = 'codex',
  stateDir,
  claudeCommand,
  antigravityCommand,
}) {
  if (
    !tls?.key ||
    !tls?.cert ||
    !tls?.ca ||
    !Array.isArray(allowedAddresses) ||
    !allowedAddresses.length ||
    allowedAddresses.some((a) => typeof a !== 'string' || !a) ||
    typeof token !== 'string' ||
    Buffer.byteLength(token) < 32
  )
    throw new Error('Invalid connection configuration');
  if (
    !projects ||
    Object.keys(projects).length !== ids.length ||
    ids.some(
      (id) =>
        !projects[id] ||
        !path.isAbsolute(projects[id].root) ||
        typeof projects[id].folder !== 'string' ||
        !projects[id].folder ||
        path.isAbsolute(projects[id].folder),
    )
  )
    throw new Error('Invalid project configuration');
  await checkVersion(command);
  const manager = new Manager(
    stateDir || path.join(projects[ids[0]].root, '.remote-chat-sessions'),
    command,
    claudeCommand,
    antigravityCommand,
  );
  async function projectCwd(id) {
    const project = projects[id];
    const root = await realpath(project.root);
    const cwd = await realpath(path.resolve(root, project.folder));
    const relative = path.relative(root, cwd);
    if (
      !relative ||
      relative === '..' ||
      relative.startsWith(`..${path.sep}`) ||
      path.isAbsolute(relative) ||
      !(await stat(cwd)).isDirectory()
    )
      throw new Error('Invalid project');
    return cwd;
  }
  const secret = Buffer.from(`Bearer ${token}`);
  return https.createServer(
    { ...tls, requestCert: true, rejectUnauthorized: true },
    async (req, res) => {
      const respond = (status, body) => {
        res.writeHead(status, {
          'content-type': 'application/json',
          'cache-control': 'no-store',
        });
        res.end(JSON.stringify(body));
      };
      const auth = Buffer.from(req.headers.authorization || '');
      if (
        !req.socket.authorized ||
        !allowedAddresses.includes(req.socket.remoteAddress) ||
        auth.length !== secret.length ||
        !timingSafeEqual(auth, secret)
      )
        return respond(403, { error: 'Forbidden' });
      const routes = [
        '/v1/catalog',
        '/v1/conversations',
        '/v1/sessions/create',
        '/v1/sessions/open',
        '/v1/sessions/send',
        '/v1/sessions/approval/respond',
      ];
      if (req.method !== 'POST' || !routes.includes(req.url))
        return respond(404, { error: 'Not found' });
      try {
        let body = '';
        for await (const chunk of req) {
          body += chunk;
          if (Buffer.byteLength(body) > 65536)
            return respond(413, { error: 'Request too large' });
        }
        const input = JSON.parse(body);
        const fields =
          req.url === '/v1/catalog'
            ? []
            : req.url === '/v1/conversations'
              ? ['projectId', 'text']
              : req.url === '/v1/sessions/create'
                ? ['projectId', 'providerId', 'modelId']
                : req.url === '/v1/sessions/open'
                  ? ['projectId', 'conversationId', 'includeHistory']
                  : req.url === '/v1/sessions/approval/respond'
                    ? ['projectId', 'conversationId', 'approvalId', 'decision']
                    : ['projectId', 'conversationId', 'sendId', 'text'];
        if (
          !input ||
          typeof input !== 'object' ||
          Array.isArray(input) ||
          Object.keys(input).some((key) => !fields.includes(key)) ||
          (req.url !== '/v1/catalog' && !ids.includes(input.projectId)) ||
          (Object.hasOwn(input, 'includeHistory') &&
            typeof input.includeHistory !== 'boolean') ||
          (fields.includes('text') &&
            (typeof input.text !== 'string' || !input.text.length)) ||
          (fields.includes('conversationId') &&
            (typeof input.conversationId !== 'string' ||
              !/^[0-9a-f-]{36}$/.test(input.conversationId))) ||
          (fields.includes('approvalId') &&
            (typeof input.approvalId !== 'string' ||
              !/^[0-9a-f-]{36}$/.test(input.approvalId) ||
              !['accept', 'decline', 'cancel'].includes(input.decision))) ||
          (fields.includes('sendId') &&
            (typeof input.sendId !== 'string' ||
              !/^[a-zA-Z0-9_-]{1,128}$/.test(input.sendId) ||
              ['__proto__', 'constructor', 'prototype'].includes(input.sendId)))
        )
          return respond(400, { error: 'Invalid request' });
        if (req.url === '/v1/catalog') {
          const cwds = [];
          if (antigravityCommand) {
            for (const id of ids) {
              try {
                cwds.push(await projectCwd(id));
              } catch {
                /* Do not query an invalid project. */
              }
            }
          }
          return respond(200, {
            projects: ids.map((id) => ({ id })),
            providers: await manager.providers(cwds),
          });
        }
        let cwd;
        try {
          cwd = await projectCwd(input.projectId);
        } catch {
          return respond(400, { error: 'Invalid project' });
        }
        if (req.url === '/v1/sessions/create') {
          const result = await manager.create(
            input.projectId,
            cwd,
            input.providerId,
            input.modelId,
          );
          return respond(
            result ? 200 : 400,
            result || { error: 'Invalid selection' },
          );
        }
        if (req.url === '/v1/sessions/open') {
          const result = await manager.open(
            input.projectId,
            cwd,
            input.conversationId,
            input.includeHistory,
          );
          return respond(result ? 200 : 404, result || { error: 'Not found' });
        }
        if (req.url === '/v1/sessions/approval/respond') {
          const result = await manager.respond(
            input.projectId,
            cwd,
            input.conversationId,
            input.approvalId,
            input.decision,
          );
          return respond(
            result.status,
            result.body || { error: 'Unable to answer' },
          );
        }
        if (req.url === '/v1/sessions/send') {
          const result = await manager.send(
            input.projectId,
            cwd,
            input.conversationId,
            input.sendId,
            input.text,
          );
          return respond(
            result.status,
            result.body || { error: 'Unable to send' },
          );
        }
        const result = await startTurn(command, cwd, input.text);
        respond(200, result);
      } catch {
        respond(500, { error: 'Unable to start conversation' });
      }
    },
  );
}
