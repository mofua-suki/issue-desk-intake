import 'dart:async';
import 'dart:convert';
import 'dart:math';

import 'package:flutter/material.dart';

import 'approval_panel.dart';
import 'history_entries.dart';
import 'remote_chat_client.dart';
import 'resume_state.dart';

void main() => runApp(const RemoteChatApp());

typedef CatalogLoader = Future<Map<String, dynamic>> Function(
  ConnectionSettings settings,
);

class RemoteChatApp extends StatelessWidget {
  const RemoteChatApp({super.key, this.loadCatalog, this.client, this.store});
  final CatalogLoader? loadCatalog;
  final RemoteChatClient? client;
  final ResumeStore? store;
  @override
  Widget build(BuildContext context) => MaterialApp(
    home: CatalogPage(loadCatalog: loadCatalog, client: client, store: store),
  );
}

class CatalogPage extends StatefulWidget {
  const CatalogPage({super.key, this.loadCatalog, this.client, this.store});
  final CatalogLoader? loadCatalog;
  final RemoteChatClient? client;
  final ResumeStore? store;
  @override
  State<CatalogPage> createState() => _CatalogPageState();
}

class _CatalogPageState extends State<CatalogPage> {
  final url = TextEditingController();
  final token = TextEditingController();
  final ca = TextEditingController();
  final identity = TextEditingController();
  final password = TextEditingController();
  Map<String, dynamic>? catalog;
  String? error;
  String? project;
  String? provider;
  String? model;
  ConnectionSettings? connected;
  String? conversation;
  String? sessionProject;
  String? sessionProvider;
  List<Approval> approvals = [];
  final approvalStatus = <String, String>{};
  String? pendingId;
  String? pendingText;
  String? pendingHash;
  ResumeState? saved;
  ResumeStore get store => widget.store ?? ResumeStore();
  final message = TextEditingController();
  final sent = <String, String>{};
  final history = <String, String>{};
  final historyTurns = <String>{};
  Timer? historyTimer;
  bool historyLoading = false;
  bool historyFailed = false;
  bool saveFailed = false;
  int historyGeneration = 0;
  bool busy = false;
  bool loading = false;

  @override
  void dispose() {
    historyGeneration++;
    historyTimer?.cancel();
    for (final controller in [url, token, ca, identity, password, message]) {
      controller.dispose();
    }
    super.dispose();
  }

  Future<void> connect() async {
    historyGeneration++;
    historyTimer?.cancel();
    historyLoading = false;
    approvalStatus.updateAll((_, status) => status == '回答中' ? '送達不明' : status);
    setState(() {
      loading = true;
      error = null;
      catalog = null;
      project = null;
      provider = null;
      model = null;
      connected = null;
      conversation = null;
      sessionProject = null;
      sessionProvider = null;
      approvals = [];
      pendingId = null;
      pendingText = null;
      pendingHash = null;
      saved = null;
      sent.clear();
      history.clear();
      historyTurns.clear();
      historyFailed = false;
      saveFailed = false;
    });
    try {
      final settings = ConnectionSettings(
        origin: url.text.trim(),
        token: token.text,
        caDer: base64Decode(
          base64.normalize(ca.text.replaceAll(RegExp(r'\s'), '')),
        ),
        pkcs12: base64Decode(
          base64.normalize(identity.text.replaceAll(RegExp(r'\s'), '')),
        ),
        password: password.text,
      );
      final result =
          await (widget.loadCatalog ??
              (widget.client ?? RemoteChatClient()).catalog)(settings);
      final projects = result['projects'] as List;
      final providers = result['providers'] as List;
      final projectIds = <String>{};
      final modelIds = <String>{};
      for (final p in projects) {
        if (!projectIds.add((p as Map)['id'] as String)) {
          throw const FormatException();
        }
      }
      for (final p in providers) {
        final providerId = (p as Map)['id'] as String;
        for (final m in p['models'] as List) {
          final modelId = (m as Map)['id'] as String;
          m['label'] as String;
          if (!modelIds.add(jsonEncode([providerId, modelId]))) {
            throw const FormatException();
          }
        }
      }
      final restored = await store.read();
      if (mounted) {
        setState(() {
          if (restored != null &&
              restored.origin == ResumeState.originOf(settings) &&
              restored.caHash == ResumeState.caOf(settings) &&
              projectIds.contains(restored.project)) {
            saved = restored;
          }
          catalog = result;
          connected = settings;
        });
      }
    } catch (_) {
      if (mounted) setState(() => error = '接続または一覧の取得に失敗しました');
    } finally {
      if (mounted) setState(() => loading = false);
    }
  }

  Future<void> persist() async {
    if (connected == null || conversation == null || sessionProject == null) {
      return;
    }
    await store.write(
      ResumeState(
        ResumeState.originOf(connected!),
        ResumeState.caOf(connected!),
        sessionProject!,
        conversation!,
        sendId: pendingId,
        textHash: pendingHash,
      ),
    );
  }

  Future<void> resume() async {
    final state = saved;
    if (state == null ||
        connected == null ||
        project != state.project ||
        busy) {
      return;
    }
    setState(() {
      busy = true;
      error = null;
    });
    try {
      final result = await client.openSession(
        connected!,
        state.project,
        state.conversation,
      );
      if (!mounted) return;
      setState(() {
        project = state.project;
        sessionProject = state.project;
        sessionProvider = null;
        conversation = state.conversation;
        pendingId = state.sendId;
        pendingHash = state.textHash;
        pendingText = null;
        saved = null;
      });
      historyGeneration++;
      applyHistory(result);
      await refreshHistory();
      if (!mounted || conversation != state.conversation) return;
      historyTimer?.cancel();
      historyTimer = Timer.periodic(
        const Duration(seconds: 2),
        (_) => refreshHistory(),
      );
    } catch (_) {
      if (mounted) setState(() => error = '保存済み会話を開けませんでした');
    } finally {
      if (mounted) setState(() => busy = false);
    }
  }

  RemoteChatClient get client => widget.client ?? RemoteChatClient();

  Future<void> createSession() async {
    if (connected == null ||
        project == null ||
        provider == null ||
        model == null ||
        busy) {
      return;
    }
    setState(() {
      busy = true;
      error = null;
    });
    try {
      final result = await client.createSession(
        connected!,
        project!,
        provider!,
        model!,
      );
      final id = result['conversationId'] as String;
      if (id.isEmpty) throw const FormatException();
      if (mounted) {
        setState(() {
          conversation = id;
          sessionProject = project;
          sessionProvider = provider;
          approvals = [];
          sent.clear();
          history.clear();
          historyTurns.clear();
          historyFailed = false;
          saveFailed = false;
        });
        await retrySave();
        historyGeneration++;
        await refreshHistory();
        if (!mounted || conversation != id) return;
        historyTimer?.cancel();
        historyTimer = Timer.periodic(const Duration(seconds: 2), (_) {
          refreshHistory();
        });
      }
    } catch (_) {
      if (mounted) setState(() => error = '会話の作成に失敗しました');
    } finally {
      if (mounted) setState(() => busy = false);
    }
  }

  Future<void> retrySave() async {
    try {
      await persist();
      if (mounted) setState(() => saveFailed = false);
    } catch (_) {
      if (mounted) setState(() => saveFailed = true);
    }
  }

  Future<void> retrySaveFromScreen() async {
    if (busy) return;
    setState(() => busy = true);
    try {
      await retrySave();
    } finally {
      if (mounted) setState(() => busy = false);
    }
  }

  Future<void> send({bool retry = false}) async {
    if (busy || conversation == null || connected == null) return;
    if (!retry) {
      if (pendingId != null || message.text.trim().isEmpty) return;
      final random = Random.secure();
      pendingId = List.generate(
        16,
        (_) => random.nextInt(256).toRadixString(16).padLeft(2, '0'),
      ).join();
      pendingText = message.text;
      pendingHash = textDigest(pendingText!);
    } else if (pendingText == null) {
      if (pendingHash != textDigest(message.text)) {
        setState(() => error = '送達不明の本文と一致しません。同じ原文を入力してください');
        return;
      }
      pendingText = message.text;
    }
    if (pendingId == null || pendingText == null) return;
    setState(() {
      busy = true;
      error = null;
    });
    try {
      await persist();
      if (mounted) setState(() => saveFailed = false);
    } catch (_) {
      if (mounted) {
        setState(() {
          if (!retry) {
            pendingId = null;
            pendingText = null;
            pendingHash = null;
          }
          error = '送信情報を保存できなかったため送信していません';
          busy = false;
        });
      }
      return;
    }
    try {
      final result = await client.sendMessage(
        connected!,
        sessionProject!,
        conversation!,
        pendingId!,
        pendingText!,
      );
      final turn = result['turnId'] as String;
      final completedText = pendingText!;
      await store.write(
        ResumeState(
          ResumeState.originOf(connected!),
          ResumeState.caOf(connected!),
          sessionProject!,
          conversation!,
        ),
      );
      if (mounted) {
        setState(() {
          saveFailed = false;
          if (!historyTurns.contains(turn)) sent[turn] = completedText;
          if (message.text == completedText) message.clear();
          pendingId = null;
          pendingText = null;
          pendingHash = null;
        });
        refreshHistory();
      }
    } on RequestTooLargeException {
      if (mounted) {
        if (!retry) {
          try {
            await store.write(
              ResumeState(
                ResumeState.originOf(connected!),
                ResumeState.caOf(connected!),
                sessionProject!,
                conversation!,
              ),
            );
            if (mounted) {
              setState(() {
                pendingId = null;
                pendingText = null;
                pendingHash = null;
                error = '本文が長すぎるため送信されませんでした。編集して再送してください';
              });
            }
          } catch (_) {
            if (mounted) setState(() => error = '送信結果を保存できませんでした。同じ送信を再試行できます');
          }
        } else {
          setState(() => error = '送達不明です。同じ送信を再試行できます');
        }
      }
    } catch (_) {
      if (mounted) setState(() => error = '送達不明です。同じ送信を再試行できます');
    } finally {
      if (mounted) setState(() => busy = false);
    }
  }

  Future<void> refreshHistory() async {
    if (historyLoading || connected == null || conversation == null) return;
    final generation = historyGeneration;
    final currentConversation = conversation!;
    final currentProject = sessionProject!;
    historyLoading = true;
    try {
      final result = await client.openSession(
        connected!,
        currentProject,
        currentConversation,
      );
      if (!mounted || generation != historyGeneration) return;
      applyHistory(result);
    } catch (_) {
      if (mounted && generation == historyGeneration) {
        setState(() => historyFailed = true);
      }
    } finally {
      if (generation == historyGeneration) historyLoading = false;
    }
  }

  void applyHistory(Map<String, dynamic> result) {
    final parsed = parseHistoryEntries(result);
    setState(() {
      final incoming = parseApprovals(result, conversation!, sessionProvider);
      final incomingIds = incoming.map((a) => a.id).toSet();
      incoming.addAll(
        approvals.where(
          (a) =>
              approvalStatus.containsKey(a.id) && !incomingIds.contains(a.id),
        ),
      );
      approvals = incoming;
      if (result['historyUnavailable'] == true) {
        for (final entry in history.entries) {
          parsed.entries.putIfAbsent(entry.key, () => entry.value);
        }
      } else {
        historyTurns.clear();
      }
      history
        ..clear()
        ..addAll(parsed.entries);
      historyTurns.addAll(parsed.turns);
      sent.removeWhere((turn, _) => historyTurns.contains(turn));
      historyFailed = result['historyUnavailable'] == true;
    });
  }

  Future<void> respondApproval(Approval approval, String decision) async {
    if (approvalStatus.containsKey(approval.id) ||
        connected == null ||
        sessionProject == null ||
        conversation == null) {
      return;
    }
    final generation = historyGeneration;
    final settings = connected!;
    final currentProject = sessionProject!;
    final currentConversation = conversation!;
    setState(() => approvalStatus[approval.id] = '回答中');
    String status;
    try {
      final result = await client.respondApproval(
        settings,
        currentProject,
        currentConversation,
        approval.id,
        decision,
      );
      status = result['status'] == 'answered' ? '回答済み' : '送達不明';
    } on ApprovalResponseException catch (e) {
      status = e.statusCode == 404 ? '会話または作業先が見つかりません' : '確認は失効または回答済みです';
    } catch (_) {
      status = '送達不明';
    }
    if (!mounted ||
        generation != historyGeneration ||
        conversation != currentConversation) {
      return;
    }
    setState(() => approvalStatus[approval.id] = status);
  }

  @override
  Widget build(BuildContext context) {
    final projects = (catalog?['projects'] as List?) ?? [];
    final providers = (catalog?['providers'] as List?) ?? [];
    final selected = providers.where((p) => p['id'] == provider);
    final models = selected.isEmpty ? [] : selected.first['models'] as List;
    return Scaffold(
      appBar: AppBar(title: const Text('作業先を選択')),
      body: ListView(
        padding: const EdgeInsets.all(16),
        children: [
          TextField(
            controller: url,
            decoration: const InputDecoration(labelText: 'PCのHTTPS URL'),
          ),
          TextField(
            controller: token,
            obscureText: true,
            decoration: const InputDecoration(labelText: '接続トークン'),
          ),
          TextField(
            controller: ca,
            obscureText: true,
            decoration: const InputDecoration(labelText: 'CA証明書 DER（Base64）'),
          ),
          TextField(
            controller: identity,
            obscureText: true,
            decoration: const InputDecoration(
              labelText: 'クライアント PKCS12（Base64）',
            ),
          ),
          TextField(
            controller: password,
            obscureText: true,
            decoration: const InputDecoration(labelText: 'PKCS12 パスワード'),
          ),
          ElevatedButton(
            onPressed: loading || busy || pendingId != null ? null : connect,
            child: const Text('接続'),
          ),
          if (loading) const CircularProgressIndicator(),
          if (error != null) Text(error!),
          if (catalog != null) ...[
            if (saved != null && conversation == null)
              ElevatedButton(
                onPressed: busy || project != saved!.project ? null : resume,
                child: const Text('保存済み会話を再開'),
              ),

            DropdownButton<String>(
              hint: const Text('作業先'),
              value: project,
              isExpanded: true,
              items: [
                for (final p in projects)
                  DropdownMenuItem<String>(
                    value: p['id'] as String,
                    child: Text(p['id'] as String),
                  ),
              ],
              onChanged: busy || conversation != null
                  ? null
                  : (v) => setState(() => project = v),
            ),
            DropdownButton<String>(
              hint: const Text('CLI'),
              value: provider,
              isExpanded: true,
              items: [
                for (final p in providers)
                  DropdownMenuItem<String>(
                    value: p['id'] as String,
                    child: Text(p['id'] as String),
                  ),
              ],
              onChanged: busy || conversation != null
                  ? null
                  : (v) => setState(() {
                      provider = v;
                      model = null;
                    }),
            ),
            DropdownButton<String>(
              hint: const Text('モデル'),
              value: model,
              isExpanded: true,
              items: [
                for (final m in models)
                  DropdownMenuItem<String>(
                    value: m['id'] as String,
                    child: Text(m['label'] as String),
                  ),
              ],
              onChanged: busy || conversation != null
                  ? null
                  : (v) => setState(() => model = v),
            ),
            ElevatedButton(
              onPressed:
                  busy ||
                      conversation != null ||
                      project == null ||
                      provider == null ||
                      model == null
                  ? null
                  : createSession,
              child: const Text('新規会話'),
            ),
            if (conversation != null) ...[
              if (saveFailed) ...[
                const Text('会話は作成されましたが、端末に保存できませんでした。保存を再試行してください'),
                ElevatedButton(
                  onPressed: busy ? null : retrySaveFromScreen,
                  child: const Text('会話の保存を再試行'),
                ),
              ],
              for (final approval in approvals)
                ApprovalPanel(
                  approval: approval,
                  status: approvalStatus[approval.id],
                  respond: (decision) => respondApproval(approval, decision),
                ),
              for (final text in history.values) Text(text),
              for (final text in sent.values) Text(text),
              if (historyFailed) const Text('履歴を取得できませんでした。再取得できます'),
              ElevatedButton(
                onPressed: historyLoading ? null : refreshHistory,
                child: const Text('履歴を再取得'),
              ),
              TextField(
                controller: message,
                enabled: !busy && (pendingId == null || pendingText == null),
                decoration: const InputDecoration(labelText: 'メッセージ'),
              ),
              ElevatedButton(
                onPressed: busy || pendingId != null ? null : () => send(),
                child: const Text('送信'),
              ),
              if (pendingId != null)
                ElevatedButton(
                  onPressed: busy ? null : () => send(retry: true),
                  child: const Text('再試行'),
                ),
            ],
          ],
        ],
      ),
    );
  }
}
