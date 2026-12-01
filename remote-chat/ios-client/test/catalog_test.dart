import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:remote_chat/main.dart';
import 'package:remote_chat/remote_chat_client.dart';
import 'package:remote_chat/resume_state.dart';

import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

void main() {
  testWidgets('操作確認は明示回答だけを同じIDへ送り二重送信しない', (tester) async {
    final client = ApprovalClient();
    await startRaceSession(tester, client);
    expect(find.text('操作確認: pwd'), findsOneWidget);
    expect(client.answers, isEmpty);
    await tester.ensureVisible(find.text('拒否'));
    await tester.tap(find.text('拒否'));
    await tester.pump();
    expect(client.answers, [
      ['project', 'conversation', 'approval-1', 'decline'],
    ]);
    expect(
      tester
          .widget<ElevatedButton>(find.widgetWithText(ElevatedButton, '拒否'))
          .onPressed,
      isNull,
    );
    client.answer.complete({'status': 'answered'});
    await tester.pump();
    expect(find.text('回答済み'), findsOneWidget);
    await tester.pump(const Duration(seconds: 2));
    expect(client.answers, hasLength(1));
  });

  testWidgets('不正な確認は表示せず失効の回答は再送しない', (tester) async {
    final client = ApprovalClient();
    client.extra = [
      {
        'approvalId': 'invalid',
        'type': 'commandExecution',
        'state': 'pending',
        'command': '',
        'cwd': '/work',
        'turnId': 'turn',
        'threadId': 'thread',
      },
      {
        'approvalId': 'other',
        'type': 'unknown',
        'state': 'pending',
        'command': 'secret',
        'cwd': '/work',
        'turnId': 'turn',
        'threadId': 'thread',
      },
    ];
    await startRaceSession(tester, client);
    expect(find.text('操作確認: secret'), findsNothing);
    expect(find.text('操作確認: pwd'), findsOneWidget);
    await tester.ensureVisible(find.text('拒否'));
    await tester.tap(find.text('拒否'));
    await tester.pump();
    client.answer.completeError(const ApprovalResponseException(409));
    await tester.pump();
    expect(find.text('確認は失効または回答済みです'), findsOneWidget);
    await tester.pump(const Duration(seconds: 2));
    expect(client.answers, hasLength(1));
  });

  testWidgets('再接続後に旧確認の回答と履歴が遅着しても新会話へ混入しない', (tester) async {
    final client = ReconnectingApprovalClient();
    await startRaceSession(tester, client);
    await tester.ensureVisible(find.text('拒否'));
    await tester.tap(find.text('拒否'));
    await tester.pump();
    client.delayOldOpen = true;
    await tester.ensureVisible(find.text('履歴を再取得'));
    await tester.tap(find.text('履歴を再取得'));
    await tester.pump();
    expect(client.oldOpenRequested, isTrue);
    await tester.ensureVisible(find.text('接続'));
    await tester.tap(find.text('接続'));
    await tester.pumpAndSettle();
    await chooseResumeOption(tester, 0, 'project');
    await chooseResumeOption(tester, 1, 'codex');
    await chooseResumeOption(tester, 2, 'Model');
    await tester.ensureVisible(find.text('新規会話'));
    await tester.tap(find.text('新規会話'));
    await tester.pumpAndSettle();
    expect(find.text('新しい会話'), findsOneWidget);
    client.oldOpen.complete(client.oldResponse!);
    client.answer.complete({'status': 'answered'});
    await tester.pump();
    await tester.pump(const Duration(seconds: 2));
    await tester.pump();
    expect(find.text('新しい会話'), findsOneWidget);
    expect(find.text('操作確認: pwd'), findsNothing);
    expect(find.text('回答済み'), findsNothing);
    expect(client.answers, [
      ['project', 'conversation', 'approval-1', 'decline'],
    ]);
  });

  Future<void> checkApprovalFailure(
    WidgetTester tester,
    Object failure,
    String expected,
  ) async {
    final client = ApprovalClient();
    await startRaceSession(tester, client);
    await tester.ensureVisible(find.text('拒否'));
    await tester.tap(find.text('拒否'));
    await tester.pump();
    client.answer.completeError(failure);
    await tester.pump();
    expect(find.text(expected), findsOneWidget);
    expect(find.text('回答済み'), findsNothing);
    await tester.pump(const Duration(seconds: 2));
    await tester.pump();
    expect(find.text(expected), findsOneWidget);
    expect(client.answers, [
      ['project', 'conversation', 'approval-1', 'decline'],
    ]);
  }

  testWidgets('操作確認の404を表示し自動再送しない', (tester) async {
    await checkApprovalFailure(
      tester,
      const ApprovalResponseException(404),
      '会話または作業先が見つかりません',
    );
  });

  testWidgets('操作確認の通信失敗を表示し自動再送しない', (tester) async {
    await checkApprovalFailure(
      tester,
      const SocketException('lost response'),
      '送達不明',
    );
  });

  testWidgets('Claudeの明示選択肢では許可を表示しない', (tester) async {
    final client = ApprovalClient();
    client.decisions = ['accept', 'decline', 'cancel'];
    await startRaceSession(tester, client, providerId: 'claude');
    expect(find.text('操作確認: pwd'), findsOneWidget);
    expect(find.text('一回許可'), findsNothing);
    expect(find.text('拒否'), findsOneWidget);
    expect(client.answers, isEmpty);
  });

  testWidgets('画面で保存した会話を再認証後に再開し未確定送信を照会する', (tester) async {
    tester.view.physicalSize = const Size(1000, 1400);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.resetPhysicalSize);
    addTearDown(tester.view.resetDevicePixelRatio);
    final dir = await tester.runAsync(
      () => Directory.systemTemp.createTemp('resume_widget_'),
    );
    addTearDown(() async => dir!.delete(recursive: true));
    final store = ObservedResumeStore(File('${dir!.path}/state.json'));
    final client = ResumeClient();

    Future<void> show({
      String origin = 'https://pc.test',
      String ca = 'Y2E=',
      bool authorized = true,
      bool twoProjects = true,
    }) async {
      await tester.pumpWidget(const SizedBox());
      await tester.pumpWidget(
        RemoteChatApp(
          store: store,
          client: client,
          loadCatalog: (_) async {
            if (!authorized) throw const SocketException('unauthorized');
            return resumeCatalog(twoProjects: twoProjects);
          },
        ),
      );
      await tester.enterText(find.byType(TextField).at(0), origin);
      await tester.enterText(find.byType(TextField).at(1), 'secret-token');
      await tester.enterText(find.byType(TextField).at(2), ca);
      await tester.enterText(find.byType(TextField).at(3), 'aWRlbnRpdHk=');
      await tester.enterText(find.byType(TextField).at(4), 'secret-password');
      final reads = store.reads;
      await tester.runAsync(() async {
        await tester.tap(find.text('接続'));
        if (authorized) await store.waitForRead(reads + 1);
      });
      await tester.pumpAndSettle();
    }

    await show();
    await chooseResumeOption(tester, 0, 'two');
    await chooseResumeOption(tester, 1, 'codex');
    await chooseResumeOption(tester, 2, 'Model');
    await tester.ensureVisible(find.text('新規会話'));
    await tester.runAsync(() async {
      await tester.tap(find.text('新規会話'));
      await store.waitForWrite(1);
    });
    await tester.pumpAndSettle();
    expect(client.created, ['two']);
    expect(find.text('途中'), findsOneWidget);
    final field = find.widgetWithText(TextField, 'メッセージ');
    await tester.ensureVisible(field);
    await tester.enterText(field, '原文');
    await tester.ensureVisible(find.text('送信'));
    await tester.runAsync(() async {
      await tester.tap(find.text('送信'));
      await store.waitForWrite(2);
    });
    await tester.pumpAndSettle();
    final original = client.sends.single;
    final saved = jsonDecode(
      (await tester.runAsync(() => store.file!.readAsString()))!,
    ) as Map;
    expect(saved.keys.toSet(), {
      'origin',
      'caHash',
      'projectId',
      'conversationId',
      'sendId',
      'textHash',
    });
    expect(saved['projectId'], 'two');
    expect(saved['conversationId'], 'conversation-two');
    expect(saved['sendId'], original[2]);
    expect(saved.values, isNot(contains('原文')));
    expect(saved.values, isNot(contains('secret-token')));
    expect(saved.values, isNot(contains('secret-password')));

    await show(authorized: false);
    expect(find.text('保存済み会話を再開'), findsNothing);
    expect(client.sends, hasLength(1));
    await show(origin: 'https://other.test');
    expect(find.text('保存済み会話を再開'), findsNothing);
    await show(ca: 'b3RoZXI=');
    expect(find.text('保存済み会話を再開'), findsNothing);
    await show(twoProjects: false);
    expect(find.text('保存済み会話を再開'), findsNothing);
    expect(client.sends, hasLength(1));

    await show();
    await chooseResumeOption(tester, 0, 'one');
    final resumeButton = find.widgetWithText(ElevatedButton, '保存済み会話を再開');
    expect(tester.widget<ElevatedButton>(resumeButton).onPressed, isNull);
    await chooseResumeOption(tester, 0, 'two');
    client.missing = true;
    await tester.ensureVisible(resumeButton);
    await tester.tap(resumeButton);
    await tester.pumpAndSettle();
    expect(find.text('保存済み会話を開けませんでした'), findsOneWidget);
    expect(find.widgetWithText(TextField, 'メッセージ'), findsNothing);
    client.missing = false;
    await tester.tap(resumeButton);
    await tester.pumpAndSettle();
    expect(client.opens.last, ['two', 'conversation-two']);
    expect(find.text('途中'), findsOneWidget);
    client.historyText = '確定';
    await tester.ensureVisible(find.text('履歴を再取得'));
    await tester.tap(find.text('履歴を再取得'));
    await tester.pumpAndSettle();
    expect(find.text('確定'), findsOneWidget);
    await tester.ensureVisible(field);
    await tester.enterText(field, '別の本文');
    await tester.ensureVisible(find.text('再試行'));
    await tester.tap(find.text('再試行'));
    await tester.pump();
    expect(client.sends, hasLength(1));
    await tester.enterText(field, '原文');
    await tester.runAsync(() async {
      await tester.tap(find.text('再試行'));
      await store.waitForWrite(4);
    });
    await tester.pumpAndSettle();
    expect(client.sends[1], original);
    await tester.enterText(field, '次の本文');
    await tester.ensureVisible(find.text('送信'));
    await tester.runAsync(() async {
      await tester.tap(find.text('送信'));
      await store.waitForWrite(6);
    });
    await tester.pumpAndSettle();
    expect(client.sends.last[0], 'two');
    expect(client.sends.last[1], 'conversation-two');
    expect(client.sends.last[2], isNot(original[2]));
    expect(client.sends.last[3], '次の本文');

    await tester.pumpWidget(const SizedBox());
    await tester.runAsync(() => store.file!.writeAsString('{broken'));
    await show();
    expect(find.text('保存済み会話を再開'), findsNothing);
  });

  testWidgets('作成後の保存失敗を再試行して同じ会話を再開する', (tester) async {
    final store = FirstWriteFailsStore();
    final client = RaceClient();
    await startRaceSession(tester, client, store: store);
    expect(find.text('会話は作成されましたが、端末に保存できませんでした。保存を再試行してください'), findsOneWidget);
    expect(find.text('会話の作成に失敗しました'), findsNothing);
    await tester.ensureVisible(find.text('会話の保存を再試行'));
    await tester.tap(find.text('会話の保存を再試行'));
    await tester.pumpAndSettle();
    expect(find.text('会話の保存を再試行'), findsNothing);
    expect(store.state?.conversation, 'conversation');
    await tester.ensureVisible(find.text('接続'));
    await tester.tap(find.text('接続'));
    await tester.pumpAndSettle();
    await chooseResumeOption(tester, 0, 'project');
    await tester.ensureVisible(find.text('保存済み会話を再開'));
    await tester.tap(find.text('保存済み会話を再開'));
    await tester.pumpAndSettle();
    expect(client.lastOpened, 'conversation');
    expect(find.widgetWithText(TextField, 'メッセージ'), findsOneWidget);
  });

  testWidgets('再開時に取得した途中応答を次の更新失敗後も表示する', (tester) async {
    final store = MemoryResumeStore();
    final client = RaceClient();
    await startRaceSession(tester, client, store: store);
    await tester.ensureVisible(find.text('接続'));
    await tester.tap(find.text('接続'));
    await tester.pumpAndSettle();
    await chooseResumeOption(tester, 0, 'project');
    client.items = [agentItem('partial', '途中応答')];
    client.historyUnavailable = false;
    client.failAfterNextOpen = true;
    await tester.ensureVisible(find.text('保存済み会話を再開'));
    await tester.tap(find.text('保存済み会話を再開'));
    await tester.pumpAndSettle();
    expect(find.text('途中応答'), findsOneWidget);
    expect(find.text('履歴を取得できませんでした。再取得できます'), findsOneWidget);
  });

  testWidgets('送信情報を保存できなければ通信せず本文を編集できる', (tester) async {
    final client = RaceClient();
    await startRaceSession(tester, client, store: FailingResumeStore());
    final field = find.widgetWithText(TextField, 'メッセージ');
    await tester.ensureVisible(field);
    await tester.enterText(field, '送信本文');
    await tester.ensureVisible(find.text('送信'));
    await tester.tap(find.text('送信'));
    await tester.pumpAndSettle();
    expect(client.sendCalls, 0);
    expect(tester.widget<TextField>(field).enabled, isTrue);
    expect(tester.widget<TextField>(field).controller!.text, '送信本文');
    expect(find.text('送信情報を保存できなかったため送信していません'), findsOneWidget);
  });

  testWidgets('履歴未対応でも保存済み項目の追加と更新を表示する', (tester) async {
    final client = RaceClient();
    client.items = [agentItem('a', 'A')];
    await startRaceSession(tester, client);
    expect(find.text('A'), findsOneWidget);
    client.items = [agentItem('a', 'A'), agentItem('b', 'B')];
    await tester.pump(const Duration(seconds: 2));
    await tester.pump();
    expect(find.text('A'), findsOneWidget);
    expect(find.text('B'), findsOneWidget);
    expect(find.text('履歴を取得できませんでした。再取得できます'), findsOneWidget);
    client.items = [agentItem('a', 'A更新'), agentItem('b', 'B')];
    await tester.pump(const Duration(seconds: 2));
    await tester.pump();
    expect(find.text('A更新'), findsOneWidget);
  });

  testWidgets('履歴未対応の応答順を反映し応答にない項目も保持する', (tester) async {
    final client = RaceClient();
    client.items = [agentItem('b', 'B'), agentItem('c', 'C')];
    await startRaceSession(tester, client);
    client.items = [agentItem('a', 'A'), agentItem('b', 'B更新')];
    await tester.pump(const Duration(seconds: 2));
    await tester.pump();
    expect(find.text('A'), findsOneWidget);
    expect(find.text('B更新'), findsOneWidget);
    expect(find.text('B'), findsNothing);
    expect(find.text('C'), findsOneWidget);
    expect(
      tester.getTopLeft(find.text('A')).dy,
      lessThan(tester.getTopLeft(find.text('B更新')).dy),
    );
    expect(find.text('履歴を取得できませんでした。再取得できます'), findsOneWidget);
  });

  testWidgets('再接続前の遅い履歴は新しい会話へ反映しない', (tester) async {
    final client = RaceClient();
    client.items = [agentItem('current', '新しい履歴')];
    await startRaceSession(tester, client);
    final delayed = Completer<Map<String, dynamic>>();
    client.delayedHistory = delayed;
    await tester.ensureVisible(find.text('履歴を再取得'));
    await tester.tap(find.text('履歴を再取得'));
    await tester.pump();
    await tester.ensureVisible(find.text('接続'));
    await tester.tap(find.text('接続'));
    await tester.pumpAndSettle();
    client.delayedHistory = null;
    await chooseResumeOption(tester, 0, 'project');
    await chooseResumeOption(tester, 1, 'codex');
    await chooseResumeOption(tester, 2, 'Model');
    await tester.ensureVisible(find.text('新規会話'));
    await tester.tap(find.text('新規会話'));
    await tester.pumpAndSettle();
    delayed.complete({
      'items': [agentItem('old', '古い履歴')],
    });
    await tester.pump();
    expect(find.text('新しい履歴'), findsOneWidget);
    expect(find.text('古い履歴'), findsNothing);
  });

  testWidgets('履歴が送信結果より先に届いても入力を一度だけ表示する', (tester) async {
    final client = RaceClient();
    await startRaceSession(tester, client);
    final field = find.byWidgetPredicate(
      (widget) =>
          widget is TextField && widget.decoration?.labelText == 'メッセージ',
    );
    await tester.ensureVisible(field);
    await tester.enterText(field, '入力');
    await tester.ensureVisible(find.text('送信'));
    await tester.tap(find.text('送信'));
    await tester.pump();
    client.items = [
      {
        'turnId': 't1',
        'item': {
          'id': 'u1',
          'type': 'userMessage',
          'content': [
            {'type': 'text', 'text': '入力'},
          ],
        },
      },
    ];
    await tester.pump(const Duration(seconds: 2));
    await tester.pump();
    expect(
      find.byWidgetPredicate((widget) => widget is Text && widget.data == '入力'),
      findsOneWidget,
    );
    client.sendResult.complete({'turnId': 't1'});
    await tester.pump();
    expect(find.text('入力'), findsOneWidget);
  });

  testWidgets('応答ヘッダーが届かない接続は終了し再接続できる', (tester) async {
    await tester.runAsync(() async {
      final dir = await Directory.systemTemp.createTemp('remote_chat_tls_');
      HttpServer? server;
      final previousOverrides = HttpOverrides.current;
      try {
        Future<void> openssl(List<String> args) async {
          final result = await Process.run('openssl', args);
          expect(result.exitCode, 0, reason: result.stderr.toString());
        }

        final key = '${dir.path}/key.pem';
        final cert = '${dir.path}/cert.pem';
        final der = '${dir.path}/cert.der';
        final identity = '${dir.path}/identity.p12';
        final clientKey = '${dir.path}/client-key.pem';
        final clientReq = '${dir.path}/client.csr';
        final clientCert = '${dir.path}/client.pem';
        await openssl([
          'req',
          '-x509',
          '-newkey',
          'rsa:2048',
          '-nodes',
          '-keyout',
          key,
          '-out',
          cert,
          '-days',
          '1',
          '-subj',
          '/CN=localhost',
          '-addext',
          'subjectAltName=DNS:localhost',
        ]);
        await openssl(['x509', '-in', cert, '-outform', 'DER', '-out', der]);
        await openssl([
          'req',
          '-new',
          '-newkey',
          'rsa:2048',
          '-nodes',
          '-keyout',
          clientKey,
          '-out',
          clientReq,
          '-subj',
          '/CN=client',
        ]);
        await openssl([
          'x509',
          '-req',
          '-in',
          clientReq,
          '-CA',
          cert,
          '-CAkey',
          key,
          '-set_serial',
          '2',
          '-days',
          '1',
          '-out',
          clientCert,
        ]);
        await openssl([
          'pkcs12',
          '-export',
          '-inkey',
          clientKey,
          '-in',
          clientCert,
          '-out',
          identity,
          '-passout',
          'pass:test',
        ]);
        final context = SecurityContext()
          ..useCertificateChain(cert)
          ..usePrivateKey(key)
          ..setClientAuthorities(cert)
          ..setTrustedCertificates(cert);
        server = await HttpServer.bindSecure(
          InternetAddress.loopbackIPv4,
          0,
          context,
          requestClientCertificate: true,
        );
        var requests = 0;
        final createdProject = Completer<String>();
        server.listen((request) async {
          requests++;
          final body = await utf8.decoder.bind(request).join();
          if (request.uri.path == '/v1/sessions/send') {
            expect(utf8.encode(body).length, greaterThan(65536));
            request.response.statusCode = HttpStatus.requestEntityTooLarge;
            await request.response.close();
            return;
          }
          // Keep the first response open; the second request proves retry works.
          if (requests > 1) {
            expect(request.certificate, isNotNull);
            expect(request.headers.value('authorization'), 'Bearer test');
            request.response.headers.contentType = ContentType.json;
            final payload = jsonDecode(body) as Map;
            if (request.uri.path == '/v1/sessions/create') {
              final project = payload['projectId'] as String;
              createdProject.complete(project);
              request.response.write(
                jsonEncode({'conversationId': 'conversation-$project'}),
              );
            } else if (request.uri.path == '/v1/sessions/open') {
              final project = payload['projectId'] as String;
              final conversation = payload['conversationId'] as String;
              if (conversation != 'conversation-$project') {
                request.response.statusCode = HttpStatus.notFound;
              } else {
                request.response.write(
                  jsonEncode({
                    'items': [agentItem('answer', '回答 $project')],
                  }),
                );
              }
            } else {
              request.response.write(jsonEncode(resumeCatalog()));
            }
            await request.response.close();
          }
        });
        HttpOverrides.global = null;
        final client = RemoteChatClient(timeout: const Duration(seconds: 2));
        final completed = [Completer<void>(), Completer<void>()];
        var attempts = 0;
        await tester.pumpWidget(
          RemoteChatApp(
            store: MemoryResumeStore(),
            client: client,
            loadCatalog: (settings) async {
              final attempt = attempts++;
              try {
                return await client.catalog(settings);
              } finally {
                completed[attempt].complete();
              }
            },
          ),
        );
        final fields = find.byType(TextField);
        await tester.enterText(
          fields.at(0),
          'https://localhost:${server.port}',
        );
        await tester.enterText(fields.at(1), 'test');
        await tester.enterText(
          fields.at(2),
          base64Encode(await File(der).readAsBytes()),
        );
        await tester.enterText(
          fields.at(3),
          base64Encode(await File(identity).readAsBytes()),
        );
        await tester.enterText(fields.at(4), 'test');
        await tester.tap(find.text('接続'));
        await tester.pump();
        await completed[0].future;
        await tester.pump();
        expect(requests, 1);
        expect(find.text('接続または一覧の取得に失敗しました'), findsOneWidget);
        expect(find.byType(DropdownButton<String>), findsNothing);
        expect(
          tester.widget<ElevatedButton>(find.byType(ElevatedButton)).onPressed,
          isNotNull,
        );
        await tester.tap(find.text('接続'));
        await tester.pump();
        await completed[1].future;
        await tester.pumpAndSettle();
        expect(requests, 2);
        expect(find.byType(DropdownButton<String>), findsNWidgets(3));
        final settings = ConnectionSettings(
          origin: 'https://localhost:${server.port}',
          token: 'test',
          caDer: await File(der).readAsBytes(),
          pkcs12: await File(identity).readAsBytes(),
          password: 'test',
        );
        final first = await client.openSession(
          settings,
          'one',
          'conversation-one',
        );
        final second = await client.openSession(
          settings,
          'two',
          'conversation-two',
        );
        expect((first['items'] as List).single['item']['text'], '回答 one');
        expect((second['items'] as List).single['item']['text'], '回答 two');
        await expectLater(
          client.openSession(settings, 'one', 'conversation-two'),
          throwsA(isA<HttpException>()),
        );
        await chooseResumeOption(tester, 0, 'two');
        await chooseResumeOption(tester, 1, 'codex');
        await chooseResumeOption(tester, 2, 'Model');
        await tester.ensureVisible(find.text('新規会話'));
        await tester.tap(find.text('新規会話'));
        expect(await createdProject.future, 'two');
        await tester.pumpAndSettle();
        await expectLater(
          client.sendMessage(
            settings,
            'project',
            'conversation',
            'id',
            'あ' * 22000,
          ),
          throwsA(isA<RequestTooLargeException>()),
        );
      } finally {
        HttpOverrides.global = previousOverrides;
        await server?.close(force: true);
        await dir.delete(recursive: true);
      }
    });
  });
  testWidgets('選択した会話に原文を送り、送達不明を同じIDで再試行する', (tester) async {
    final client = FakeClient();
    await tester.pumpWidget(
      RemoteChatApp(
        store: MemoryResumeStore(),
        client: client,
        loadCatalog: (_) async => {
          'projects': [
            {'id': 'one'},
            {'id': 'two'},
          ],
          'providers': [
            {
              'id': 'codex',
              'models': [
                {'id': 'a', 'label': 'Alpha'},
              ],
            },
            {
              'id': 'other',
              'models': [
                {'id': 'b', 'label': 'Beta'},
              ],
            },
            {
              'id': 'third',
              'models': [
                {'id': 'c', 'label': 'Gamma'},
              ],
            },
          ],
        },
      ),
    );
    await tester.enterText(
      find.byType(TextField).at(0),
      'https://example.test',
    );
    await tester.enterText(find.byType(TextField).at(1), 'token');
    await tester.tap(find.text('接続'));
    await tester.pumpAndSettle();
    Future<void> choose(int index, String label) async {
      final dropdown = find.byType(DropdownButton<String>).at(index);
      await tester.ensureVisible(dropdown);
      await tester.tap(dropdown);
      await tester.pumpAndSettle();
      await tester.tap(find.text(label).last);
      await tester.pumpAndSettle();
    }

    await choose(0, 'two');
    await choose(1, 'codex');
    await choose(2, 'Alpha');
    await choose(1, 'third');
    expect(
      tester
          .widget<DropdownButton<String>>(
            find.byType(DropdownButton<String>).at(2),
          )
          .value,
      isNull,
    );
    await choose(2, 'Gamma');
    await tester.ensureVisible(find.text('新規会話'));
    await tester.tap(find.text('新規会話'));
    await tester.pumpAndSettle();
    expect(client.created, [
      'https://example.test',
      'token',
      'two',
      'third',
      'c',
    ]);
    expect(find.text('途中'), findsOneWidget);
    client.historyText = '確定';
    await tester.scrollUntilVisible(
      find.text('履歴を再取得'),
      200,
      scrollable: find.byType(Scrollable).first,
    );
    await tester.tap(find.text('履歴を再取得'));
    await tester.pumpAndSettle();
    expect(find.text('途中'), findsNothing);
    expect(find.text('確定'), findsOneWidget);
    await tester.tap(find.text('履歴を再取得'));
    await tester.pumpAndSettle();
    expect(find.text('確定'), findsOneWidget);
    client.failHistory = true;
    await tester.tap(find.text('履歴を再取得'));
    await tester.pumpAndSettle();
    expect(find.text('確定'), findsOneWidget);
    expect(find.text('履歴を取得できませんでした。再取得できます'), findsOneWidget);
    client.failHistory = false;
    final field = find.byWidgetPredicate(
      (widget) =>
          widget is TextField && widget.decoration?.labelText == 'メッセージ',
    );
    await tester.ensureVisible(field);
    await tester.enterText(field, '   ');
    await tester.ensureVisible(find.text('送信'));
    await tester.tap(find.text('送信'));
    await tester.pump();
    expect(client.sends, isEmpty);
    await tester.enterText(field, '画像を作成');
    await tester.tap(find.text('送信'));
    await tester.pumpAndSettle();
    expect(find.text('送達不明です。同じ送信を再試行できます'), findsOneWidget);
    await tester.scrollUntilVisible(
      find.text('再試行'),
      200,
      scrollable: find.byType(Scrollable).first,
    );
    await tester.tap(find.text('再試行'));
    await tester.pumpAndSettle();
    expect(client.sends.length, 2);
    expect(client.sends[0], client.sends[1]);
    expect(client.sends[0][0], 'two');
    expect(client.sends[0][1], 'conversation');
    expect(client.sends[0][3], '画像を作成');
    await tester.enterText(field, '  次の指示  ');
    await tester.tap(find.text('送信'));
    await tester.pump();
    expect(
      tester
          .widget<ElevatedButton>(find.widgetWithText(ElevatedButton, '送信'))
          .onPressed,
      isNull,
    );
    expect(client.sends.length, 3);
    client.finishThird.complete();
    await tester.pumpAndSettle();
    expect(client.sends.last[3], '  次の指示  ');
    expect(client.sends.last[2], isNot(client.sends.first[2]));
    final oversized = 'あ' * 22000;
    client.rejectNext = true;
    tester
        .state<ScrollableState>(find.byType(Scrollable).first)
        .position
        .jumpTo(0);
    await tester.pumpAndSettle();
    await tester.scrollUntilVisible(
      field,
      200,
      scrollable: find.byType(Scrollable).first,
    );
    await tester.enterText(field, oversized);
    await tester.scrollUntilVisible(
      find.text('送信'),
      200,
      scrollable: find.byType(Scrollable).first,
    );
    await tester.tap(find.text('送信'));
    await tester.pumpAndSettle();
    tester
        .state<ScrollableState>(find.byType(Scrollable).first)
        .position
        .jumpTo(0);
    await tester.pumpAndSettle();
    expect(find.text('本文が長すぎるため送信されませんでした。編集して再送してください'), findsOneWidget);
    await tester.scrollUntilVisible(
      field,
      200,
      scrollable: find.byType(Scrollable).first,
    );
    expect(tester.widget<TextField>(field).controller!.text, oversized);
    expect(find.text('再試行'), findsNothing);
    await tester.enterText(field, '短い本文');
    await tester.scrollUntilVisible(
      find.text('送信'),
      200,
      scrollable: find.byType(Scrollable).first,
    );
    await tester.tap(find.text('送信'));
    await tester.pumpAndSettle();
    expect(client.sends.last[3], '短い本文');
    expect(client.sends.last[2], isNot(client.sends[3][2]));
    tester
        .state<ScrollableState>(find.byType(Scrollable).first)
        .position
        .jumpTo(0);
    await tester.pumpAndSettle();
    await tester.scrollUntilVisible(
      field,
      200,
      scrollable: find.byType(Scrollable).first,
    );
    expect(tester.widget<TextField>(field).controller!.text, isEmpty);
    tester
        .state<ScrollableState>(find.byType(Scrollable).first)
        .position
        .jumpTo(0);
    await tester.pumpAndSettle();
    client.delayedHistory = Completer<Map<String, dynamic>>();
    await tester.scrollUntilVisible(
      find.text('履歴を再取得'),
      200,
      scrollable: find.byType(Scrollable).first,
    );
    final before = client.historyCalls;
    await tester.tap(find.text('履歴を再取得'));
    await tester.pump();
    await tester.tap(find.text('履歴を再取得'));
    await tester.pump();
    expect(client.historyCalls, before + 1);
    await tester.pumpWidget(const SizedBox());
    client.delayedHistory!.complete({'items': []});
    await tester.pump();
    expect(tester.takeException(), isNull);
  });

  test('HTTPS 以外の接続先を拒否する', () async {
    final settings = ConnectionSettings(
      origin: 'http://localhost',
      token: 'secret',
      caDer: Uint8List(0),
      pkcs12: Uint8List(0),
      password: 'secret',
    );
    await expectLater(
      RemoteChatClient().catalog(settings),
      throwsFormatException,
    );
  });
}

Map<String, dynamic> agentItem(String id, String text) => {
  'turnId': 't1',
  'item': {'id': id, 'type': 'agentMessage', 'text': text},
};

Future<void> startRaceSession(
  WidgetTester tester,
  RaceClient client, {
  ResumeStore? store,
  String providerId = 'codex',
}) async {
  tester.view.physicalSize = const Size(1000, 1200);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.resetPhysicalSize);
  addTearDown(tester.view.resetDevicePixelRatio);
  await tester.pumpWidget(
    RemoteChatApp(
      store: store ?? MemoryResumeStore(),
      client: client,
      loadCatalog: (_) async => {
        'projects': [
          {'id': 'project'},
        ],
        'providers': [
          {
            'id': providerId,
            'models': [
              {'id': 'model', 'label': 'Model'},
            ],
          },
        ],
      },
    ),
  );
  await tester.enterText(find.byType(TextField).at(0), 'https://example.test');
  await tester.tap(find.text('接続'));
  await tester.pumpAndSettle();
  for (final choice in [(0, 'project'), (1, providerId), (2, 'Model')]) {
    final dropdown = find.byType(DropdownButton<String>).at(choice.$1);
    await tester.ensureVisible(dropdown);
    await tester.tap(dropdown);
    await tester.pumpAndSettle();
    await tester.tap(find.text(choice.$2).last);
    await tester.pumpAndSettle();
  }
  await tester.ensureVisible(find.text('新規会話'));
  await tester.tap(find.text('新規会話'));
  await tester.pumpAndSettle();
}

class RaceClient extends FakeClient {
  List<Map<String, dynamic>> items = [];
  final sendResult = Completer<Map<String, dynamic>>();
  int sendCalls = 0;
  String? lastOpened;
  bool failAfterNextOpen = false;
  bool failOpen = false;
  bool historyUnavailable = true;

  @override
  Future<Map<String, dynamic>> openSession(
    ConnectionSettings settings,
    String projectId,
    String conversationId,
  ) async {
    lastOpened = conversationId;
    if (failOpen) throw const SocketException('history failed');
    if (failAfterNextOpen) {
      failAfterNextOpen = false;
      failOpen = true;
    }
    if (delayedHistory != null) return delayedHistory!.future;
    return {'historyUnavailable': historyUnavailable, 'items': items};
  }

  @override
  Future<Map<String, dynamic>> sendMessage(
    ConnectionSettings settings,
    String projectId,
    String conversationId,
    String sendId,
    String text,
  ) {
    sendCalls++;
    return sendResult.future;
  }
}

class FakeClient extends RemoteChatClient {
  List<String>? created;
  final sends = <List<String>>[];
  final finishThird = Completer<void>();
  bool rejectNext = false;
  bool failHistory = false;
  String historyText = '途中';
  int historyCalls = 0;
  Completer<Map<String, dynamic>>? delayedHistory;
  @override
  Future<Map<String, dynamic>> createSession(
    ConnectionSettings settings,
    String projectId,
    String providerId,
    String modelId,
  ) async {
    created = [settings.origin, settings.token, projectId, providerId, modelId];
    return {'conversationId': 'conversation'};
  }

  @override
  Future<Map<String, dynamic>> openSession(
    ConnectionSettings settings,
    String projectId,
    String conversationId,
  ) async {
    historyCalls++;
    if (delayedHistory != null) return delayedHistory!.future;
    if (failHistory) throw const SocketException('history failed');
    return {
      'items': [
        {
          'turnId': 'history-turn',
          'item': {'id': 'answer', 'type': 'agentMessage', 'text': historyText},
        },
      ],
    };
  }

  @override
  Future<Map<String, dynamic>> sendMessage(
    ConnectionSettings settings,
    String projectId,
    String conversationId,
    String sendId,
    String text,
  ) async {
    sends.add([projectId, conversationId, sendId, text]);
    if (rejectNext) {
      rejectNext = false;
      throw const RequestTooLargeException();
    }
    if (sends.length == 1) throw const SocketException('lost response');
    if (sends.length == 3) await finishThird.future;
    return {'turnId': 'turn'};
  }
}

class MemoryResumeStore extends ResumeStore {
  ResumeState? state;
  @override
  Future<ResumeState?> read() async => state;
  @override
  Future<void> write(ResumeState state) async {
    this.state = state;
  }
}

Map<String, dynamic> resumeCatalog({bool twoProjects = true}) => {
  'projects': [
    {'id': 'one'},
    if (twoProjects) {'id': 'two'},
  ],
  'providers': [
    {
      'id': 'codex',
      'models': [
        {'id': 'model', 'label': 'Model'},
      ],
    },
  ],
};

Future<void> chooseResumeOption(
  WidgetTester tester,
  int index,
  String label,
) async {
  final dropdown = find.byType(DropdownButton<String>).at(index);
  await tester.ensureVisible(dropdown);
  await tester.tap(dropdown);
  await tester.pumpAndSettle();
  await tester.tap(find.text(label).last);
  await tester.pumpAndSettle();
}

class ObservedResumeStore extends ResumeStore {
  ObservedResumeStore(File file) : super(file: file);
  int reads = 0;
  int writes = 0;
  Completer<void>? changed;
  void signal() {
    final current = changed;
    changed = null;
    current?.complete();
  }

  Future<void> waitForRead(int count) async {
    while (reads < count) {
      changed ??= Completer<void>();
      await changed!.future;
    }
  }

  Future<void> waitForWrite(int count) async {
    while (writes < count) {
      changed ??= Completer<void>();
      await changed!.future;
    }
  }

  @override
  Future<ResumeState?> read() async {
    final result = await super.read();
    reads++;
    signal();
    return result;
  }

  @override
  Future<void> write(ResumeState state) async {
    await super.write(state);
    writes++;
    signal();
  }
}

class ResumeClient extends RemoteChatClient {
  final created = <String>[];
  final opens = <List<String>>[];
  final sends = <List<String>>[];
  bool missing = false;
  String historyText = '途中';
  @override
  Future<Map<String, dynamic>> createSession(
    ConnectionSettings settings,
    String projectId,
    String providerId,
    String modelId,
  ) async {
    created.add(projectId);
    return {'conversationId': 'conversation-$projectId'};
  }

  @override
  Future<Map<String, dynamic>> openSession(
    ConnectionSettings settings,
    String projectId,
    String conversationId,
  ) async {
    opens.add([projectId, conversationId]);
    if (missing) throw const SocketException('not found');
    return {
      'items': [agentItem('answer', historyText)],
    };
  }

  @override
  Future<Map<String, dynamic>> sendMessage(
    ConnectionSettings settings,
    String projectId,
    String conversationId,
    String sendId,
    String text,
  ) async {
    sends.add([projectId, conversationId, sendId, text]);
    if (sends.length == 1) throw const SocketException('lost response');
    return {'turnId': 'turn-${sends.length}'};
  }
}

class FailingResumeStore extends MemoryResumeStore {
  int writes = 0;
  @override
  Future<void> write(ResumeState state) async {
    writes++;
    if (writes == 2) throw const FileSystemException('save failed');
    await super.write(state);
  }
}

class FirstWriteFailsStore extends MemoryResumeStore {
  bool first = true;
  @override
  Future<void> write(ResumeState state) async {
    if (first) {
      first = false;
      throw const FileSystemException('save failed');
    }
    await super.write(state);
  }
}

class ApprovalClient extends RaceClient {
  final answers = <List<String>>[];
  List<Map<String, dynamic>> extra = [];
  List<String>? decisions;
  final answer = Completer<Map<String, dynamic>>();
  @override
  Future<Map<String, dynamic>> openSession(
    ConnectionSettings settings,
    String projectId,
    String conversationId,
  ) async => {
    'conversationId': conversationId,
    'threadId': 'thread',
    'items': [],
    'approvals': [
      {
        'approvalId': 'approval-1',
        if (decisions != null) 'decisions': decisions,
        'type': 'commandExecution',
        'state': 'pending',
        'command': 'pwd',
        'cwd': '/work',
        'turnId': 'turn',
        'threadId': 'thread',
      },
      ...extra,
    ],
  };
  @override
  Future<Map<String, dynamic>> respondApproval(
    ConnectionSettings settings,
    String projectId,
    String conversationId,
    String approvalId,
    String decision,
  ) {
    answers.add([projectId, conversationId, approvalId, decision]);
    return answer.future;
  }
}

class ReconnectingApprovalClient extends ApprovalClient {
  bool delayOldOpen = false;
  bool oldOpenRequested = false;
  int createdCount = 0;
  final oldOpen = Completer<Map<String, dynamic>>();
  Map<String, dynamic>? oldResponse;

  @override
  Future<Map<String, dynamic>> createSession(
    ConnectionSettings settings,
    String projectId,
    String providerId,
    String modelId,
  ) async => {
    'conversationId': createdCount++ == 0 ? 'conversation' : 'new-conversation',
  };

  @override
  Future<Map<String, dynamic>> openSession(
    ConnectionSettings settings,
    String projectId,
    String conversationId,
  ) async {
    if (conversationId == 'new-conversation') {
      return {
        'items': [agentItem('new', '新しい会話')],
        'approvals': [],
      };
    }
    final response = await super.openSession(
      settings,
      projectId,
      conversationId,
    );
    if (delayOldOpen) {
      oldOpenRequested = true;
      oldResponse = response;
      return oldOpen.future;
    }
    return response;
  }
}
