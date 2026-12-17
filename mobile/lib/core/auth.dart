import 'dart:async';

import 'package:flutter_riverpod/flutter_riverpod.dart';

import 'api_client.dart';
import 'models.dart';
import 'storage.dart';

class AuthState {
  const AuthState({
    this.loading = true,
    this.user,
    this.baseUrl,
    this.error,
    this.reconnecting = false,
    this.hasSession = false,
    this.fatalStartup = false,
  });

  final bool loading;
  final AppUser? user;
  final String? baseUrl;
  final String? error;

  /// Stored credentials exist but the server could not be reached yet. The app
  /// stays signed in and keeps retrying in the background.
  final bool reconnecting;

  /// Whether credentials were found on disk, even if they could not be
  /// validated because the device is offline.
  final bool hasSession;

  /// Secure storage could not be read at startup; the startup error screen is
  /// shown instead of the onboarding form.
  final bool fatalStartup;

  bool get signedIn => user != null || hasSession;

  AuthState copyWith({
    bool? loading,
    AppUser? user,
    bool clearUser = false,
    String? baseUrl,
    String? error,
    bool clearError = false,
    bool? reconnecting,
    bool? hasSession,
    bool? fatalStartup,
  }) => AuthState(
    loading: loading ?? this.loading,
    user: clearUser ? null : (user ?? this.user),
    baseUrl: baseUrl ?? this.baseUrl,
    error: clearError ? null : (error ?? this.error),
    reconnecting: reconnecting ?? this.reconnecting,
    hasSession: hasSession ?? this.hasSession,
    fatalStartup: fatalStartup ?? this.fatalStartup,
  );
}

final storageProvider = Provider<StorageService>((ref) => StorageService());

final authProvider = NotifierProvider<AuthController, AuthState>(
  AuthController.new,
);

final apiClientProvider = Provider<ApiClient>((ref) {
  final baseUrl = ref.watch(authProvider).baseUrl ?? '';
  return ApiClient(
    baseUrl: baseUrl,
    storage: ref.watch(storageProvider),
    onSessionExpired: () =>
        ref.read(authProvider.notifier).handleSessionExpired(),
  );
});

class AuthController extends Notifier<AuthState> {
  StorageService get _storage => ref.read(storageProvider);

  Timer? _retryTimer;
  int _retryAttempt = 0;
  bool _reconnecting = false;
  bool _expiryHandled = false;

  static const _retryDelaysSeconds = [5, 10, 20, 40, 60];

  @override
  AuthState build() {
    ref.onDispose(() => _retryTimer?.cancel());
    Future.microtask(_restore);
    return const AuthState();
  }

  Future<void> _restore() async {
    String? baseUrl;
    String? session;
    String? token;
    try {
      baseUrl = await _storage.getBaseUrl();
      if (baseUrl != null && baseUrl.isNotEmpty) {
        session = await _storage.getOidcSession();
        token = await _storage.getApiToken();
      }
    } catch (_) {
      // The Keystore/secure storage could not be read. Never leave the app on
      // the splash screen: surface a retryable error and let the user sign in.
      state = const AuthState(
        loading: false,
        error: 'Could not read the saved login. Tap retry, or sign in again.',
        fatalStartup: true,
      );
      return;
    }

    if (baseUrl == null || baseUrl.isEmpty) {
      state = const AuthState(loading: false);
      return;
    }
    final hasCreds =
        (session != null && session.isNotEmpty) ||
        (token != null && token.isNotEmpty);
    if (!hasCreds) {
      state = AuthState(loading: false, baseUrl: baseUrl);
      return;
    }

    await _validate(baseUrl);
  }

  /// Validates stored credentials once.
  ///
  /// A definitive auth rejection (401/403) means the stored session is dead and
  /// is cleared. Any transient failure — offline, timeout, 5xx — keeps the
  /// credentials and moves to an offline/reconnecting state with background
  /// retries. A generic exception is treated as transient, never as a reason
  /// to erase the login.
  Future<void> _validate(String baseUrl) async {
    try {
      final user = await ApiClient(baseUrl: baseUrl, storage: _storage).me();
      _retryAttempt = 0;
      _retryTimer?.cancel();
      _expiryHandled = false;
      state = AuthState(
        loading: false,
        baseUrl: baseUrl,
        user: user,
        hasSession: true,
      );
    } on ApiException catch (e) {
      if (e.statusCode == 401 || e.statusCode == 403) {
        await _clearAuthSafely();
        state = AuthState(loading: false, baseUrl: baseUrl);
        return;
      }
      _goOffline(baseUrl);
    } catch (_) {
      _goOffline(baseUrl);
    }
  }

  void _goOffline(String baseUrl) {
    state = AuthState(
      loading: false,
      baseUrl: baseUrl,
      hasSession: true,
      reconnecting: true,
    );
    _scheduleRetry();
  }

  void _scheduleRetry() {
    _retryTimer?.cancel();
    final index = _retryAttempt < _retryDelaysSeconds.length
        ? _retryAttempt
        : _retryDelaysSeconds.length - 1;
    final delay = Duration(seconds: _retryDelaysSeconds[index]);
    _retryAttempt++;
    _retryTimer = Timer(delay, () => unawaited(_reconnect()));
  }

  Future<void> _reconnect() async {
    if (_reconnecting) return;
    final baseUrl = state.baseUrl;
    if (baseUrl == null || baseUrl.isEmpty || !state.hasSession) return;
    _reconnecting = true;
    try {
      final user = await ApiClient(baseUrl: baseUrl, storage: _storage).me();
      _retryAttempt = 0;
      _retryTimer?.cancel();
      if (!state.hasSession) return;
      _expiryHandled = false;
      state = AuthState(
        loading: false,
        baseUrl: baseUrl,
        user: user,
        hasSession: true,
      );
    } on ApiException catch (e) {
      if (e.statusCode == 401 || e.statusCode == 403) {
        await _clearAuthSafely();
        state = AuthState(loading: false, baseUrl: baseUrl);
        return;
      }
      _scheduleRetry();
    } catch (_) {
      _scheduleRetry();
    } finally {
      _reconnecting = false;
    }
  }

  /// Manual retry from the offline banner or the startup error screen.
  Future<void> reconnectNow() async {
    _retryTimer?.cancel();
    _retryAttempt = 0;
    if (state.hasSession) {
      await _reconnect();
    } else {
      retryRestore();
    }
  }

  /// Re-runs startup restore (used by the storage-error retry screen).
  void retryRestore() {
    _retryTimer?.cancel();
    _retryAttempt = 0;
    state = const AuthState();
    Future.microtask(_restore);
  }

  /// Central hook fired by [ApiClient] on HTTP 401/403. Runs once per expiry so
  /// a burst of failed requests triggers a single sign-out.
  Future<void> handleSessionExpired() async {
    if (_expiryHandled) return;
    if (state.user == null && !state.hasSession) return;
    _expiryHandled = true;
    _retryTimer?.cancel();
    final baseUrl = state.baseUrl;
    await _clearAuthSafely();
    state = AuthState(
      loading: false,
      baseUrl: baseUrl,
      error: 'Your session has expired. Sign in again.',
    );
  }

  Future<void> _clearAuthSafely() async {
    try {
      await _storage.clearAuth();
    } catch (_) {
      // The Keystore write failed; the in-memory state is still signed out and
      // a later launch will re-validate (and clear) the stale credentials.
    }
  }

  Future<bool> testConnection(String baseUrl) async {
    state = state.copyWith(clearError: true);
    final ok = await ApiClient.testConnection(baseUrl);
    if (!ok) {
      state = state.copyWith(error: 'Could not reach that GitLens server.');
    }
    return ok;
  }

  Future<bool> oidcEnabled(String baseUrl) => ApiClient.oidcEnabledAt(baseUrl);

  Future<bool> loginWithToken(String baseUrl, String token) async {
    state = state.copyWith(loading: true, clearError: true);
    try {
      await _storage.setBaseUrl(baseUrl);
      await _storage.setOidcSession(null);
      await _storage.setApiToken(token);
      final user = await ApiClient(baseUrl: baseUrl, storage: _storage).me();
      _markSignedIn();
      state = AuthState(
        loading: false,
        baseUrl: baseUrl,
        user: user,
        hasSession: true,
      );
      return true;
    } on ApiException catch (e) {
      await _clearAuthSafely();
      state = AuthState(
        loading: false,
        baseUrl: baseUrl,
        error: e.statusCode == 401
            ? 'That API token was not accepted.'
            : e.message,
      );
      return false;
    } catch (_) {
      await _clearAuthSafely();
      state = AuthState(
        loading: false,
        baseUrl: baseUrl,
        error: 'Sign-in failed. Check the server address and token.',
      );
      return false;
    }
  }

  /// Exchanges a one-time system-browser OIDC code for the signed session
  /// credential. The caller then stores it through [loginWithOidc].
  Future<String> exchangeOidcCode(String baseUrl, String code) =>
      ApiClient(baseUrl: baseUrl, storage: _storage).exchangeMobileAuthCode(code);

  Future<bool> loginWithOidc(String baseUrl, String session) async {
    state = state.copyWith(loading: true, clearError: true);
    try {
      await _storage.setBaseUrl(baseUrl);
      await _storage.setApiToken(null);
      await _storage.setOidcSession(session);
      final user = await ApiClient(baseUrl: baseUrl, storage: _storage).me();
      _markSignedIn();
      state = AuthState(
        loading: false,
        baseUrl: baseUrl,
        user: user,
        hasSession: true,
      );
      return true;
    } on ApiException catch (e) {
      await _clearAuthSafely();
      state = AuthState(
        loading: false,
        baseUrl: baseUrl,
        error: e.statusCode == 401
            ? 'The OIDC session was not accepted. Try again.'
            : e.message,
      );
      return false;
    } catch (_) {
      await _clearAuthSafely();
      state = AuthState(
        loading: false,
        baseUrl: baseUrl,
        error: 'Sign-in did not complete. Try again.',
      );
      return false;
    }
  }

  void _markSignedIn() {
    _expiryHandled = false;
    _retryAttempt = 0;
    _retryTimer?.cancel();
    _reconnecting = false;
  }

  Future<void> logout() async {
    final baseUrl = state.baseUrl;
    _retryTimer?.cancel();
    _retryAttempt = 0;
    _reconnecting = false;
    _expiryHandled = false;
    await _clearAuthSafely();
    state = AuthState(loading: false, baseUrl: baseUrl);
  }
}
