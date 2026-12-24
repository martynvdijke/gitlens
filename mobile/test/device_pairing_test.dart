import 'dart:convert';
import 'dart:typed_data';

import 'package:dio/dio.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:gitlens/core/device_pairing.dart';

class _FakeAdapter implements HttpClientAdapter {
  _FakeAdapter(this.handler);

  final Future<ResponseBody> Function(RequestOptions options, String? body)
  handler;

  @override
  Future<ResponseBody> fetch(
    RequestOptions options,
    Stream<Uint8List>? requestStream,
    Future<void>? cancelFuture,
  ) async {
    String? body;
    if (requestStream != null) {
      final bytes = <int>[];
      await for (final chunk in requestStream) {
        bytes.addAll(chunk);
      }
      body = utf8.decode(bytes);
    }
    return handler(options, body);
  }

  @override
  void close({bool force = false}) {}
}

ResponseBody _jsonBody(
  Object body, {
  int status = 200,
  Map<String, List<String>> headers = const {},
}) {
  return ResponseBody.fromString(
    jsonEncode(body),
    status,
    headers: {
      Headers.contentTypeHeader: [Headers.jsonContentType],
      ...headers,
    },
  );
}

Dio _dioWith(
  Future<ResponseBody> Function(RequestOptions options, String? body) handler,
) {
  final dio = Dio(
    BaseOptions(
      validateStatus: (_) => true,
      headers: const {'Accept': 'application/json'},
    ),
  );
  dio.httpClientAdapter = _FakeAdapter(handler);
  return dio;
}

DevicePairingStart _sampleStart() => const DevicePairingStart(
  deviceCode: 'device-code-123',
  userCode: 'K7M4QX',
  verificationUri: 'https://gitlens.example.com/auth/device',
  verificationUriComplete:
      'https://gitlens.example.com/auth/device?code=K7M4QX',
  expiresIn: 600,
  interval: 2,
);

void main() {
  group('formatPairingCode', () {
    test('groups six characters as ABC-DEF', () {
      expect(formatPairingCode('k7m4qx'), 'K7M-4QX');
      expect(formatPairingCode(' K7M4QX '), 'K7M-4QX');
      expect(formatPairingCode('short'), 'SHORT');
    });
  });

  group('DevicePairingClient.start', () {
    test('posts device_name and parses the start payload', () async {
      RequestOptions? seen;
      String? seenBody;
      final client = DevicePairingClient(
        dio: _dioWith((options, body) async {
          seen = options;
          seenBody = body;
          return _jsonBody({
            'device_code': 'abc',
            'user_code': 'k7m4qx',
            'verification_uri': 'https://gitlens.example.com/auth/device',
            'verification_uri_complete':
                'https://gitlens.example.com/auth/device?code=K7M4QX',
            'expires_in': 600,
            'interval': 2,
          });
        }),
      );

      final start = await client.start(
        'https://gitlens.example.com/',
        deviceName: 'Pixel 9',
      );
      expect(
        seen?.uri.toString(),
        'https://gitlens.example.com/auth/device/start',
      );
      expect(jsonDecode(seenBody!), {'device_name': 'Pixel 9'});
      expect(start.deviceCode, 'abc');
      expect(start.userCode, 'K7M4QX');
      expect(start.displayCode, 'K7M-4QX');
      expect(start.verificationUri, 'https://gitlens.example.com/auth/device');
      expect(start.expiresIn, 600);
      expect(start.interval, 2);
    });

    test('accepts a nested data envelope and derives complete URI', () async {
      final client = DevicePairingClient(
        dio: _dioWith((options, body) async {
          return _jsonBody({
            'data': {
              'device_code': 'abc',
              'user_code': 'ABCDEF',
              'verification_uri': 'https://gitlens.example.com/auth/device',
              'expires_in': 600,
              'interval': 2,
            },
          });
        }),
      );
      final start = await client.start('https://gitlens.example.com');
      expect(start.userCode, 'ABCDEF');
      expect(
        start.verificationUriComplete,
        'https://gitlens.example.com/auth/device?code=ABCDEF',
      );
    });

    test('throws on missing fields and server errors', () async {
      final bad = DevicePairingClient(
        dio: _dioWith(
          (options, body) async => _jsonBody({'user_code': 'K7M4QX'}),
        ),
      );
      await expectLater(
        bad.start('https://gitlens.example.com'),
        throwsA(isA<DevicePairingException>()),
      );

      final limited = DevicePairingClient(
        dio: _dioWith((options, body) async {
          return _jsonBody({
            'error': 'rate_limited',
            'error_description': 'Too many requests',
          }, status: 429);
        }),
      );
      await expectLater(
        limited.start('https://gitlens.example.com'),
        throwsA(
          isA<DevicePairingException>().having(
            (e) => e.message,
            'message',
            'Too many requests',
          ),
        ),
      );
    });

    test('maps network failures to DevicePairingException', () async {
      final client = DevicePairingClient(
        dio: _dioWith((options, body) async {
          throw DioException(
            requestOptions: options,
            type: DioExceptionType.connectionError,
          );
        }),
      );
      await expectLater(
        client.start('https://gitlens.example.com'),
        throwsA(isA<DevicePairingException>()),
      );
    });
  });

  group('DevicePairingClient.poll', () {
    test('maps approved response to a token', () async {
      final client = DevicePairingClient(
        dio: _dioWith((options, body) async {
          expect(
            options.uri.toString(),
            'https://gitlens.example.com/auth/device/poll',
          );
          expect(jsonDecode(body!), {'device_code': 'device-code-123'});
          return _jsonBody({
            'token': 'glt_new_token',
            'token_type': 'Bearer',
            'expires_in': 0,
            'user': {'id': 1, 'username': 'alice'},
          });
        }),
      );
      final result = await client.poll(
        'https://gitlens.example.com',
        'device-code-123',
      );
      expect(result, isA<PairingApproved>());
      final approved = result as PairingApproved;
      expect(approved.token, 'glt_new_token');
      expect(approved.tokenType, 'Bearer');
      expect(approved.user?['username'], 'alice');
    });

    test('maps pending and slow_down with Retry-After', () async {
      var call = 0;
      final client = DevicePairingClient(
        dio: _dioWith((options, body) async {
          call++;
          if (call == 1) {
            return _jsonBody(
              {'error': 'authorization_pending', 'error_description': 'wait'},
              status: 400,
              headers: {
                'retry-after': ['2'],
              },
            );
          }
          return _jsonBody(
            {'error': 'slow_down'},
            status: 400,
            headers: {
              'retry-after': ['5'],
            },
          );
        }),
      );
      final pending = await client.poll('https://g.example', 'd');
      expect(pending, isA<PairingPending>());
      expect((pending as PairingPending).retryAfterSeconds, 2);
      final slow = await client.poll('https://g.example', 'd');
      expect(slow, isA<PairingSlowDown>());
      expect((slow as PairingSlowDown).retryAfterSeconds, 5);
    });

    test('maps terminal errors', () async {
      Future<DevicePairingPollResult> pollError(String error) {
        final client = DevicePairingClient(
          dio: _dioWith((options, body) async {
            return _jsonBody({'error': error}, status: 400);
          }),
        );
        return client.poll('https://g.example', 'd');
      }

      expect(await pollError('access_denied'), isA<PairingAccessDenied>());
      expect(await pollError('expired_token'), isA<PairingExpired>());
      expect(await pollError('invalid_grant'), isA<PairingInvalidGrant>());
    });

    test('maps network failures to PairingNetworkError', () async {
      final client = DevicePairingClient(
        dio: _dioWith((options, body) async {
          throw DioException(
            requestOptions: options,
            type: DioExceptionType.connectionError,
          );
        }),
      );
      final result = await client.poll('https://g.example', 'd');
      expect(result, isA<PairingNetworkError>());
    });
  });

  test('sample start model exposes grouped display code', () {
    expect(_sampleStart().displayCode, 'K7M-4QX');
  });
}
