import 'package:flutter/material.dart';

class Approval {
  Approval(this.id, this.command, this.cwd, this.turnId, this.decisions);
  final String id, command, cwd, turnId;
  final List<String> decisions;
}

List<Approval> parseApprovals(
  Map<String, dynamic> result,
  String conversation,
  String? provider,
) {
  if (result['conversationId'] != conversation ||
      result['approvals'] is! List) {
    return [];
  }
  final values = <Approval>[];
  final ids = <String>{};
  for (final item in result['approvals'] as List) {
    if (item is! Map ||
        item['type'] != 'commandExecution' ||
        item['state'] != 'pending') {
      continue;
    }
    if (result['threadId'] is! String ||
        item['threadId'] != result['threadId']) {
      continue;
    }
    final id = item['approvalId'],
        command = item['command'],
        cwd = item['cwd'],
        turn = item['turnId'];
    if ([id, command, cwd, turn].any((v) => v is! String || v.trim().isEmpty)) {
      continue;
    }
    if (!ids.add(id as String)) continue;
    final raw = item['decisions'];
    List<String> choices;
    if (!item.containsKey('decisions')) {
      choices = provider == 'codex' || provider == 'antigravity'
          ? ['accept', 'decline', 'cancel']
          : [];
    } else if (raw is List &&
        raw.every(
          (v) => v is String && ['accept', 'decline', 'cancel'].contains(v),
        )) {
      choices = ['accept', 'decline', 'cancel']
          .where(
            (v) =>
                raw.contains(v) &&
                (v != 'accept' ||
                    provider == 'codex' ||
                    provider == 'antigravity'),
          )
          .toList();
    } else {
      choices = [];
    }
    if (choices.isNotEmpty) {
      values.add(
        Approval(id, command as String, cwd as String, turn as String, choices),
      );
    }
  }
  return values;
}

class ApprovalPanel extends StatelessWidget {
  const ApprovalPanel({
    super.key,
    required this.approval,
    required this.status,
    required this.respond,
  });
  final Approval approval;
  final String? status;
  final void Function(String) respond;
  @override
  Widget build(BuildContext context) => Card(
    child: Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Text('操作確認: ${approval.command}'),
        Text('作業ディレクトリ: ${approval.cwd}'),
        Text('ターン: ${approval.turnId}'),
        if (status != null) Text(status!),
        for (final decision in approval.decisions)
          ElevatedButton(
            onPressed: status == null ? () => respond(decision) : null,
            child: Text(
              {'accept': '一回許可', 'decline': '拒否', 'cancel': '中断'}[decision]!,
            ),
          ),
      ],
    ),
  );
}
