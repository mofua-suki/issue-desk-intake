import 'dart:convert';

({Map<String, String> entries, Set<String> turns}) parseHistoryEntries(
  Map<String, dynamic> result,
) {
  final entries = <String, String>{};
  final turns = <String>{};
  for (final value in result['items'] as List) {
    final entry = value as Map;
    final turn = entry['turnId'] as String;
    final item = entry['item'] as Map;
    final id = item['id'] as String;
    String? text;
    if (item['type'] == 'agentMessage') {
      text = item['text'] as String?;
    } else if (item['type'] == 'userMessage') {
      final content = item['content'] as List;
      text = content
          .whereType<Map>()
          .where((part) => part['type'] == 'text')
          .map((part) => part['text'] as String)
          .join();
      turns.add(turn);
    }
    if (text != null) entries[jsonEncode([turn, id])] = text;
  }
  return (entries: entries, turns: turns);
}
