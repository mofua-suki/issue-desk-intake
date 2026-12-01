import { spawn } from 'node:child_process';
import { createInterface } from 'node:readline';
import { randomUUID } from 'node:crypto';
import { setTimeout, clearTimeout } from 'node:timers';

// A single process handles one request; no tool approval is granted here.
function run(
  command,
  { cwd, model, resume, text, onEvent, onSession, approval },
) {
  return new Promise((resolve, reject) => {
    const args = [
      '-p',
      '--verbose',
      '--input-format',
      'stream-json',
      '--output-format',
      'stream-json',
      '--include-partial-messages',
      '--permission-mode',
      'default',
      '--permission-prompts',
      'host',
    ];
    if (model) args.push('--model', model);
    if (resume) args.push('--resume', resume);
    const child = spawn(command, args, {
      cwd,
      stdio: ['pipe', 'pipe', 'ignore'],
    });
    const lines = createInterface({ input: child.stdout });
    const requestId = randomUUID();
    let ready = false,
      done = false,
      sessionId = resume || null;
    let chain = Promise.resolve();
    let hasDelta = false;
    let sessionReported = false;
    let inputSent = false;
    const timer = setTimeout(
      () => finish(new Error('Claude timeout')),
      text === undefined ? 30000 : 300000,
    );
    let closing = false;
    let killTimer;
    let outcome;
    function finish(error, result) {
      if (closing) return;
      closing = true;
      approval?.close();
      clearTimeout(timer);
      lines.close();
      outcome = { error, result };
      if (child.exitCode !== null || child.signalCode !== null) return settle();
      child.kill();
      killTimer = setTimeout(() => child.kill('SIGKILL'), 1000);
    }
    function settle() {
      if (done || !outcome) return;
      done = true;
      clearTimeout(killTimer);
      chain.then(
        () => (outcome.error ? reject(outcome.error) : resolve(outcome.result)),
        reject,
      );
    }
    function write(value) {
      if (!child.stdin.writable) return finish(new Error('Claude unavailable'));
      child.stdin.write(JSON.stringify(value) + '\n');
    }
    function deny(id, decision = 'cancel') {
      if (closing || !child.stdin.writable)
        throw new Error('Claude unavailable');
      write({
        type: 'control_response',
        response: {
          subtype: 'success',
          request_id: id,
          response: {
            behavior: 'deny',
            message:
              decision === 'decline'
                ? 'Tool approval declined'
                : 'Tool approval is unavailable',
          },
        },
      });
    }
    if (approval) approval.respond = deny;
    child.on('error', () => finish(new Error('Claude unavailable')));
    child.stdin.on('error', () => finish(new Error('Claude unavailable')));
    child.on('exit', () => {
      approval?.close();
      if (closing) settle();
    });
    child.on('close', () => {
      if (!closing) finish(new Error('Claude exited'));
      settle();
    });
    lines.on('line', (line) => {
      let message;
      try {
        message = JSON.parse(line);
      } catch {
        return finish(new Error('Invalid Claude response'));
      }
      if (message.session_id !== undefined) {
        if (
          typeof message.session_id !== 'string' ||
          !message.session_id ||
          (sessionId && sessionId !== message.session_id)
        )
          return finish(new Error('Claude session mismatch'));
        if (inputSent && !sessionReported && onSession) {
          sessionReported = true;
          const id = message.session_id;
          chain = chain.then(() => onSession(id));
          chain.catch((error) => finish(error));
        }
        sessionId = message.session_id;
      }
      if (
        message.type === 'control_request' &&
        message.request?.subtype === 'can_use_tool'
      ) {
        try {
          if (approval) approval.request(message, sessionId, inputSent);
          else deny(message.request_id);
        } catch (error) {
          finish(error);
        }
        return;
      }
      if (
        !ready &&
        message.type === 'control_response' &&
        message.response?.request_id === requestId
      ) {
        const models = message.response?.response?.models;
        if (
          message.response.subtype !== 'success' ||
          !Array.isArray(models) ||
          models.some(
            (m) =>
              !m ||
              typeof m.value !== 'string' ||
              !m.value ||
              typeof m.displayName !== 'string' ||
              !m.displayName,
          )
        )
          return finish(new Error('Invalid Claude models'));
        if (
          text !== undefined &&
          !models.some((entry) => entry.value === model)
        )
          return finish(new Error('Claude model unavailable'));
        ready = true;
        if (text === undefined)
          return finish(
            null,
            models.map((m) => ({ id: m.value, label: m.displayName })),
          );
        inputSent = true;
        write({
          type: 'user',
          message: { role: 'user', content: [{ type: 'text', text }] },
        });
        return;
      }
      if (!ready || text === undefined) return;
      const delta =
        message.type === 'stream_event' &&
        message.event?.type === 'content_block_delta' &&
        message.event.delta?.type === 'text_delta'
          ? message.event.delta.text
          : null;
      if (delta !== null) {
        if (typeof delta !== 'string' || !sessionId)
          return finish(new Error('Invalid Claude delta'));
        hasDelta = true;
        chain = chain.then(() => onEvent(sessionId, delta));
        chain.catch((error) => finish(error));
      }
      if (message.type === 'assistant' && !hasDelta) {
        const content = message.message?.content;
        if (!Array.isArray(content) || !sessionId)
          return finish(new Error('Invalid Claude assistant'));
        const text = content
          .filter((part) => part?.type === 'text')
          .map((part) => part.text);
        if (text.some((part) => typeof part !== 'string'))
          return finish(new Error('Invalid Claude text'));
        if (text.length) {
          hasDelta = true;
          chain = chain.then(() => onEvent(sessionId, text.join('')));
          chain.catch((error) => finish(error));
        }
      }
      if (message.type === 'result') {
        approval?.close();
        if (!sessionId || message.is_error || message.subtype !== 'success')
          return finish(new Error('Claude turn failed'));
        chain.then(
          () => finish(null, { sessionId }),
          (error) => finish(error),
        );
      }
    });
    write({
      type: 'control_request',
      request_id: requestId,
      request: { subtype: 'initialize' },
    });
  });
}

export function claudeCatalog(command) {
  return run(command, {});
}

export function claudeTurn(command, options) {
  return run(command, options);
}
