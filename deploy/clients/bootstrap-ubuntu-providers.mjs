import fs from 'node:fs';
import process from 'node:process';
const selectionFile = '/state/providers.json';
const reviewerFile = '/state/reviewer.json';
const providers = ['codex', 'claude', 'antigravity'];

function normalize(selected) {
  if (
    !Array.isArray(selected) ||
    selected.length === 0 ||
    new Set(selected).size !== selected.length ||
    selected.some((id) => !providers.includes(id))
  ) {
    throw new Error(
      'AIはcodex、claude、antigravityから重複なく1〜3種を選んでください。',
    );
  }
  return providers.filter((id) => selected.includes(id));
}

function read(file, validate, missing) {
  let fd;
  try {
    fd = fs.openSync(
      file,
      fs.constants.O_RDONLY | fs.constants.O_NOFOLLOW | fs.constants.O_NONBLOCK,
    );
  } catch (error) {
    if (error.code === 'ENOENT') return missing;
    throw error;
  }
  try {
    const stat = fs.fstatSync(fd);
    if (!stat.isFile() || stat.size > 1024)
      throw new Error('AI選択の保存形式が不正です。');
    return validate(JSON.parse(fs.readFileSync(fd, 'utf8')));
  } finally {
    fs.closeSync(fd);
  }
}

function reviewer(value) {
  if (value !== 'opposite' && !providers.includes(value))
    throw new Error('レビュー担当が不正です。');
  return value;
}

function capabilityNames(raw) {
  const value = JSON.parse(raw);
  if (!value || typeof value !== 'object' || Array.isArray(value))
    throw new Error('Worker機能の応答はJSONオブジェクトで指定してください。');
  return [
    ...(value.providersFileVersion === 1 ? ['providers'] : []),
    ...(value.reviewerFileVersion === 1 ? ['reviewer'] : []),
  ];
}

function save(file, requested, validate, missing) {
  // A hard link publishes the complete file without overwriting a concurrent selection.
  const dir = fs.mkdtempSync('/state/.providers-');
  const temporary = dir + '/selection.json';
  try {
    fs.writeFileSync(temporary, JSON.stringify(requested) + '\n', {
      mode: 0o600,
      flush: true,
    });
    try {
      fs.linkSync(temporary, file);
    } catch (error) {
      if (error.code !== 'EEXIST') throw error;
    }
    return read(file, validate, missing);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
}

try {
  const [action, input] = process.argv.slice(2);
  let selected;
  switch (action) {
    case 'normalize':
      selected = normalize(input.split(','));
      break;
    case 'menu':
      selected = normalize(
        input.split(',').map((number) => {
          const key = number.trim();
          return /^[123]$/.test(key) ? providers[Number(key) - 1] : undefined;
        }),
      );
      break;
    case 'read':
      selected = read(selectionFile, normalize, []);
      break;
    case 'save':
      selected = save(
        selectionFile,
        normalize(input.split(',')),
        normalize,
        [],
      );
      break;
    case 'read-reviewer':
      selected = [read(reviewerFile, reviewer, '')];
      break;
    case 'save-reviewer':
      selected = [save(reviewerFile, reviewer(input), reviewer, '')];
      break;
    case 'capabilities':
      selected = capabilityNames(input);
      break;
    default:
      throw new Error('操作が不正です。');
  }
  process.stdout.write(selected.join(','));
} catch {
  process.stderr.write(
    'AI選択の入力または /state/providers.json と /state/reviewer.json を確認してください。\n',
  );
  process.exitCode = 1;
}
