import 'dart:convert';
import 'dart:io';

import 'package:crypto/crypto.dart';
import 'package:path_provider/path_provider.dart';

import 'remote_chat_client.dart';

String textDigest(String text) => sha256.convert(utf8.encode(text)).toString();

class ResumeState {
  ResumeState(
    this.origin,
    this.caHash,
    this.project,
    this.conversation, {
    this.sendId,
    this.textHash,
  });
  final String origin, caHash, project, conversation;
  final String? sendId, textHash;

  static String originOf(ConnectionSettings settings) =>
      Uri.parse(settings.origin).origin;
  static String caOf(ConnectionSettings settings) =>
      sha256.convert(settings.caDer).toString();

  Map<String, Object?> toJson() => {
    'origin': origin,
    'caHash': caHash,
    'projectId': project,
    'conversationId': conversation,
    if (sendId != null) 'sendId': sendId,
    if (textHash != null) 'textHash': textHash,
  };

  static ResumeState? parse(Object? value) {
    if (value is! Map) return null;
    final origin = value['origin'];
    final caHash = value['caHash'];
    final project = value['projectId'];
    final conversation = value['conversationId'];
    final sendId = value['sendId'];
    final textHash = value['textHash'];
    final hash = RegExp(r'^[0-9a-f]{64}$');
    final id = RegExp(r'^[A-Za-z0-9_-]{1,128}$');
    if (origin is! String ||
        caHash is! String ||
        !hash.hasMatch(caHash) ||
        project is! String ||
        project.isEmpty ||
        conversation is! String ||
        conversation.isEmpty ||
        (sendId == null) != (textHash == null) ||
        (sendId != null &&
            (sendId is! String ||
                !id.hasMatch(sendId) ||
                sendId == 'constructor' ||
                sendId == 'prototype' ||
                sendId == '__proto__' ||
                textHash is! String ||
                !hash.hasMatch(textHash)))) {
      return null;
    }
    final uri = Uri.tryParse(origin);
    if (uri == null ||
        uri.scheme != 'https' ||
        uri.host.isEmpty ||
        uri.userInfo.isNotEmpty ||
        uri.origin != origin) {
      return null;
    }
    return ResumeState(
      origin,
      caHash,
      project,
      conversation,
      sendId: sendId as String?,
      textHash: textHash as String?,
    );
  }
}

class ResumeStore {
  ResumeStore({this.file});
  final File? file;
  Future<File> _file() async =>
      file ??
      File(
        '${(await getApplicationSupportDirectory()).path}/remote-chat-resume.json',
      );
  Future<ResumeState?> read() async {
    try {
      return ResumeState.parse(
        jsonDecode(await (await _file()).readAsString()),
      );
    } catch (_) {
      return null;
    }
  }

  Future<void> write(ResumeState state) async {
    final target = await _file();
    await target.parent.create(recursive: true);
    final temp = File('${target.path}.tmp');
    await temp.writeAsString(jsonEncode(state.toJson()), flush: true);
    await temp.rename(target.path);
  }
}
