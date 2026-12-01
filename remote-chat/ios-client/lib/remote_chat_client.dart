import 'dart:convert';
import 'dart:io';

import 'package:flutter/services.dart';

class RequestTooLargeException implements Exception {
  const RequestTooLargeException();
}

class ApprovalResponseException implements Exception {
  const ApprovalResponseException(this.statusCode);
  final int statusCode;
}

class ConnectionSettings {
  const ConnectionSettings({
    required this.origin,
    required this.token,
    required this.caDer,
    required this.pkcs12,
    required this.password,
  });
  final String origin;
  final String token;
  final Uint8List caDer;
  final Uint8List pkcs12;
  final String password;
}

class RemoteChatClient {
  RemoteChatClient({this.timeout = const Duration(seconds: 10)});

  final Duration timeout;

  Future<Map<String, dynamic>> catalog(ConnectionSettings settings) async {
    final definition = jsonDecode(
      await rootBundle.loadString('assets/catalog_request.json'),
    ) as Map<String, dynamic>;
    return _post(settings, definition['path'] as String, definition['body']);
  }

  Future<Map<String, dynamic>> createSession(
    ConnectionSettings settings,
    String projectId,
    String providerId,
    String modelId,
  ) async => _sessionRequest(settings, 'create', {
    'projectId': projectId,
    'providerId': providerId,
    'modelId': modelId,
  });

  Future<Map<String, dynamic>> openSession(
    ConnectionSettings settings,
    String projectId,
    String conversationId,
  ) async => _sessionRequest(settings, 'open', {
    'projectId': projectId,
    'conversationId': conversationId,
    'includeHistory': true,
  });

  Future<Map<String, dynamic>> sendMessage(
    ConnectionSettings settings,
    String projectId,
    String conversationId,
    String sendId,
    String text,
  ) async => _sessionRequest(settings, 'send', {
    'projectId': projectId,
    'conversationId': conversationId,
    'sendId': sendId,
    'text': text,
  });

  Future<Map<String, dynamic>> respondApproval(
    ConnectionSettings settings,
    String projectId,
    String conversationId,
    String approvalId,
    String decision,
  ) async => _sessionRequest(settings, 'approval', {
    'projectId': projectId,
    'conversationId': conversationId,
    'approvalId': approvalId,
    'decision': decision,
  });

  Future<Map<String, dynamic>> _sessionRequest(
    ConnectionSettings settings,
    String operation,
    Map<String, dynamic> body,
  ) async {
    final routes = jsonDecode(
      await rootBundle.loadString('assets/session_requests.json'),
    ) as Map<String, dynamic>;
    return _post(
      settings,
      routes[operation] as String,
      body,
      approvalResponse: operation == 'approval',
    );
  }

  Future<Map<String, dynamic>> _post(
    ConnectionSettings settings,
    String path,
    Object? body, {
    bool approvalResponse = false,
  }) async {
    final origin = Uri.parse(settings.origin);
    if (origin.scheme != 'https' ||
        origin.host.isEmpty ||
        origin.userInfo.isNotEmpty ||
        (origin.path.isNotEmpty && origin.path != '/') ||
        origin.hasQuery ||
        origin.hasFragment) {
      throw const FormatException('接続先を確認してください');
    }
    final route = Uri.parse(path);
    if (route.hasScheme ||
        route.hasAuthority ||
        !route.path.startsWith('/') ||
        route.path.startsWith('//') ||
        route.hasQuery ||
        route.hasFragment) {
      throw const FormatException('通信定義が不正です');
    }
    final context = SecurityContext(withTrustedRoots: false);
    if (Platform.isLinux) {
      final encoded = base64.encode(settings.caDer);
      final lines = <String>[];
      for (var i = 0; i < encoded.length; i += 64) {
        lines.add(
          encoded.substring(
            i,
            i + 64 > encoded.length ? encoded.length : i + 64,
          ),
        );
      }
      context.setTrustedCertificatesBytes(
        utf8.encode(
          '-----BEGIN CERTIFICATE-----\n${lines.join('\n')}\n-----END CERTIFICATE-----\n',
        ),
      );
    } else {
      context.setTrustedCertificatesBytes(settings.caDer);
    }
    context.usePrivateKeyBytes(settings.pkcs12, password: settings.password);
    if (Platform.isLinux) {
      context.useCertificateChainBytes(
        settings.pkcs12,
        password: settings.password,
      );
    }
    final client = HttpClient(context: context);
    try {
      return await _request(
        client,
        origin,
        route,
        settings,
        body,
        approvalResponse,
      ).timeout(timeout);
    } finally {
      client.close(force: true);
    }
  }

  Future<Map<String, dynamic>> _request(
    HttpClient client,
    Uri origin,
    Uri route,
    ConnectionSettings settings,
    Object? body,
    bool approvalResponse,
  ) async {
    final request = await client.postUrl(origin.resolveUri(route));
    request.followRedirects = false;
    request.headers.set(
      HttpHeaders.authorizationHeader,
      'Bearer ${settings.token}',
    );
    request.headers.contentType = ContentType.json;
    request.write(jsonEncode(body));
    final response = await request.close();
    if (response.statusCode != HttpStatus.ok) {
      await response.drain<void>();
      if (response.statusCode == HttpStatus.requestEntityTooLarge) {
        throw const RequestTooLargeException();
      }
      if (approvalResponse &&
          (response.statusCode == 404 || response.statusCode == 409)) {
        throw ApprovalResponseException(response.statusCode);
      }
      throw const HttpException('要求に失敗しました');
    }
    final responseBody = await utf8.decoder.bind(response).join();
    return jsonDecode(responseBody) as Map<String, dynamic>;
  }
}
