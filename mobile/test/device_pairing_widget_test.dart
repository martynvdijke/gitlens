import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:gitlens/core/api_client.dart';
import 'package:gitlens/core/auth.dart';
import 'package:gitlens/core/device_pairing.dart';
import 'package:gitlens/core/models.dart';
import 'package:gitlens/core/storage.dart';
import 'package:gitlens/features/onboarding/onboarding_screen.dart';

class _FakeStorage extends StorageService {
  String? baseUrl;
  String? session;
  String? token;

  @override
  Future<String?> getBaseUrl() async => baseUrl;

  @override
  Future<void> setBaseUrl(String url) async => baseUrl = url;

  @override
  Future<String?> getOidcSession() async => session;

  @override
  Future<void> setOidcSession(String? value) async => session = value;

  @override
  Future<String?> getApiToken() async => token;

  @override
  Future<void> setApiToken(String? value) async => token = value;

  @override
  Future<void> clearAuth() async {
    session = null;
    token = null;
  }
}

class _FakeAuthController extends AuthController {
  final List<(String, String)> tokenLogins = [];

  @override
  AuthState build() => const AuthState(loading: false);

  @override
  Future<bool> loginWithToken(String baseUrl, String token) async {
    tokenLogins.add((baseUrl, token));
    state = AuthState(
      loading: false,
      baseUrl: baseUrl,
      hasSession: true,
      user: AppUser(
        id: 1,
        username: 'alice',
        name: 'Alice',
        avatarUrl: '',
        role: 'user',
      ),
    );
    return true;
  }
}

class _FakePairingClient extends DevicePairingClient {
  _FakePairingClient({required this.onStart, this.polls = const []});

  final Future<DevicePairingStart> Function(String serverUrl) onStart;
  final List<DevicePairingPollResult> polls;
  final List<String> polledCodes = [];
  int _pollIndex = 0;

  @override
  Future<DevicePairingStart> start(String serverUrl, {String? deviceName}) =>
      onStart(serverUrl);

  @override
  Future<DevicePairingPollResult> poll(
    String serverUrl,
    String deviceCode,
  ) async {
    polledCodes.add(deviceCode);
    if (_pollIndex >= polls.length) {
      return const PairingPending(retryAfterSeconds: 1);
    }
    return polls[_pollIndex++];
  }
}

const _start = DevicePairingStart(
  deviceCode: 'device-code-1',
  userCode: 'K7M4QX',
  verificationUri: 'https://gitlens.vandijke.xyz/auth/device',
  verificationUriComplete:
      'https://gitlens.vandijke.xyz/auth/device?code=K7M4QX',
  expiresIn: 600,
  interval: 2,
);

Future<void> _pumpOnboarding(
  WidgetTester tester, {
  required _FakeStorage storage,
  _FakeAuthController? auth,
}) async {
  await tester.pumpWidget(
    ProviderScope(
      overrides: [
        storageProvider.overrideWithValue(storage),
        if (auth != null) authProvider.overrideWith(() => auth),
      ],
      child: const MaterialApp(home: OnboardingScreen()),
    ),
  );
  await tester.pump();
  await tester.pump();
}

void main() {
  setUp(() {
    ApiClientOidcProbe.override = (ref, baseUrl) async => false;
    ApiClientDemoProbe.override = (ref, baseUrl) async =>
        PublicAuthConfig.disabled;
    DevicePairingProbe.delayOverride = null;
    DevicePairingProbe.launchOverride = null;
    DevicePairingProbe.copyOverride = null;
    DevicePairingProbe.clientOverride = null;
  });

  tearDown(() {
    ApiClientOidcProbe.override = null;
    ApiClientDemoProbe.override = null;
    DevicePairingProbe.delayOverride = null;
    DevicePairingProbe.launchOverride = null;
    DevicePairingProbe.copyOverride = null;
    DevicePairingProbe.clientOverride = null;
  });

  testWidgets('sign in with code shows code, opens browser and copies code', (
    tester,
  ) async {
    final gate = Completer<void>();
    DevicePairingProbe.delayOverride = (duration) => gate.future;
    Uri? launched;
    String? copied;
    DevicePairingProbe.launchOverride = (url) async {
      launched = url;
      return true;
    };
    DevicePairingProbe.copyOverride = (text) async {
      copied = text;
    };
    final client = _FakePairingClient(onStart: (url) async => _start);
    DevicePairingProbe.clientOverride = client;

    final storage = _FakeStorage();
    await _pumpOnboarding(tester, storage: storage);

    expect(find.text('Sign in with code'), findsOneWidget);
    expect(find.text('Sign in with SSO'), findsNothing);

    await tester.tap(find.text('Sign in with code'));
    await tester.pump();
    await tester.pump();

    expect(find.text('Pair this device'), findsOneWidget);
    expect(find.text('K7M-4QX'), findsOneWidget);
    expect(
      find.textContaining('https://gitlens.vandijke.xyz/auth/device'),
      findsWidgets,
    );

    await tester.ensureVisible(find.text('Open browser'));
    await tester.pump();
    await tester.tap(find.text('Open browser'));
    await tester.pump();
    expect(
      launched.toString(),
      'https://gitlens.vandijke.xyz/auth/device?code=K7M4QX',
    );

    await tester.ensureVisible(find.text('Copy code'));
    await tester.pump();
    await tester.tap(find.text('Copy code'));
    await tester.pump();
    expect(copied, 'K7M4QX');

    expect(client.polledCodes, isEmpty);

    await tester.ensureVisible(find.text('Cancel'));
    await tester.pump();
    await tester.tap(find.text('Cancel'));
    await tester.pump();
    expect(find.text('Pair this device'), findsNothing);
    expect(find.text('Sign in with code'), findsOneWidget);
    gate.complete();
    await tester.pump();
    expect(client.polledCodes, isEmpty);
    // Poll loop is cancelled by the generation counter.
  });

  testWidgets('approval hands the minted token to the auth controller', (
    tester,
  ) async {
    DevicePairingProbe.delayOverride = (duration) async {};
    final client = _FakePairingClient(
      onStart: (url) async => _start,
      polls: const [
        PairingPending(retryAfterSeconds: 1),
        PairingApproved(token: 'glt_paired_token'),
      ],
    );
    DevicePairingProbe.clientOverride = client;
    final auth = _FakeAuthController();
    final storage = _FakeStorage();
    await _pumpOnboarding(tester, storage: storage, auth: auth);

    await tester.tap(find.text('Sign in with code'));
    for (var i = 0; i < 12; i++) {
      await tester.pump(const Duration(milliseconds: 10));
    }

    expect(auth.tokenLogins, [
      ('https://gitlens.vandijke.xyz', 'glt_paired_token'),
    ]);
    expect(client.polledCodes.length, greaterThanOrEqualTo(2));
  });

  testWidgets('denied pairing shows a retryable error and keeps the card', (
    tester,
  ) async {
    DevicePairingProbe.delayOverride = (duration) async {};
    final client = _FakePairingClient(
      onStart: (url) async => _start,
      polls: const [PairingAccessDenied()],
    );
    DevicePairingProbe.clientOverride = client;
    final storage = _FakeStorage();
    await _pumpOnboarding(tester, storage: storage);

    await tester.tap(find.text('Sign in with code'));
    for (var i = 0; i < 8; i++) {
      await tester.pump(const Duration(milliseconds: 10));
    }

    expect(find.textContaining('denied'), findsOneWidget);
    expect(find.text('K7M-4QX'), findsOneWidget);
    expect(find.text('Cancel'), findsOneWidget);
  });

  testWidgets('transient network errors retry until a terminal error', (
    tester,
  ) async {
    DevicePairingProbe.delayOverride = (duration) async {};
    final client = _FakePairingClient(
      onStart: (url) async => _start,
      polls: const [
        PairingNetworkError('offline'),
        PairingPending(retryAfterSeconds: 1),
        PairingExpired(),
      ],
    );
    DevicePairingProbe.clientOverride = client;
    final storage = _FakeStorage();
    await _pumpOnboarding(tester, storage: storage);

    await tester.tap(find.text('Sign in with code'));
    for (var i = 0; i < 16; i++) {
      await tester.pump(const Duration(milliseconds: 10));
    }

    expect(find.textContaining('expired'), findsOneWidget);
    expect(client.polledCodes.length, greaterThanOrEqualTo(3));
  });

  testWidgets('start failure shows an error without a pairing card', (
    tester,
  ) async {
    DevicePairingProbe.clientOverride = _FakePairingClient(
      onStart: (url) async =>
          throw const DevicePairingException('Server says no'),
    );
    final storage = _FakeStorage();
    await _pumpOnboarding(tester, storage: storage);

    await tester.tap(find.text('Sign in with code'));
    await tester.pump();
    await tester.pump();

    expect(find.text('Server says no'), findsOneWidget);
    expect(find.text('Pair this device'), findsNothing);
  });
}
