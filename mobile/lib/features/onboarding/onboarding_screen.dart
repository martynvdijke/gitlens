import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:url_launcher/url_launcher.dart' as launcher;

import '../../core/api_client.dart';
import '../../core/auth.dart';
import '../../core/config.dart';
import '../../core/device_pairing.dart';
import '../../core/oidc_login.dart';
import '../../core/server_url.dart';
import '../../ui/brand.dart';
import '../../ui/theme.dart';

class OnboardingScreen extends ConsumerStatefulWidget {
  const OnboardingScreen({super.key});

  @override
  ConsumerState<OnboardingScreen> createState() => _OnboardingScreenState();
}

class _OnboardingScreenState extends ConsumerState<OnboardingScreen> {
  final _urlController = TextEditingController();
  final _tokenController = TextEditingController();

  bool _urlValid = false;
  bool _checking = false;
  bool _testing = false;
  bool _submitting = false;
  bool _obscureToken = true;
  bool _oidcEnabled = false;
  bool _demoEnabled = false;
  String? _demoLogin;
  String? _demoToken;
  bool _demoSubmitting = false;
  String? _urlError;
  String? _formError;
  Timer? _debounce;
  int _oidcGeneration = 0;
  String? _oidcForUrl;

  // Device pairing (6-character code) state.
  DevicePairingStart? _pairing;
  bool _pairingStarting = false;
  String? _pairingError;
  String? _pairingStatus;
  int _pairingGeneration = 0;

  @override
  void initState() {
    super.initState();
    _loadSavedAddress();
  }

  Future<void> _loadSavedAddress() async {
    // A previously saved address always wins; otherwise fall back to the
    // hosted default instance on first run.
    final saved = await ref.read(storageProvider).getBaseUrl();
    final address = saved != null && saved.isNotEmpty
        ? saved
        : defaultServerUrl;
    if (!mounted) return;
    final valid = serverUrlError(address) == null;
    setState(() {
      _urlController.text = address;
      _urlValid = valid;
    });
    if (valid) await _checkAuthOptions(normalizeServerUrl(address));
  }

  void _onUrlChanged(String value) {
    _debounce?.cancel();
    _oidcGeneration++;
    _cancelPairing(notify: false);
    final normalized = normalizeServerUrl(value);
    setState(() {
      _urlValid = false;
      _urlError = null;
      _formError = null;
      _checking = false;
      if (_oidcForUrl != normalized) {
        _oidcEnabled = false;
        _demoEnabled = false;
        _demoLogin = null;
        _demoToken = null;
        _oidcForUrl = null;
      }
    });
    if (serverUrlError(value) != null) return;
    _debounce = Timer(
      const Duration(milliseconds: 500),
      () => _checkAuthOptions(normalized),
    );
  }

  Future<void> _checkAuthOptions(String baseUrl) async {
    final generation = ++_oidcGeneration;
    if (mounted) setState(() => _checking = true);
    // Start both probes together so switching servers doesn't fire requests
    // twice, and drop the result if a newer URL has already superseded it.
    final oidcFuture = ApiClientOidcProbe.oidcEnabled(ref, baseUrl);
    final demoFuture = ApiClientDemoProbe.config(ref, baseUrl);
    final enabled = await oidcFuture;
    final demo = await demoFuture;
    if (!mounted || generation != _oidcGeneration) return;
    setState(() {
      _oidcEnabled = enabled;
      _demoEnabled = demo.demoEnabled;
      _demoLogin = demo.demoLogin;
      _demoToken = demo.demoToken;
      _oidcForUrl = baseUrl;
      _checking = false;
    });
  }

  String? _validateUrl() {
    final error = serverUrlError(_urlController.text);
    if (error != null) setState(() => _urlError = error);
    return error;
  }

  Future<void> _testConnection() async {
    if (_validateUrl() != null) return;
    final baseUrl = normalizeServerUrl(_urlController.text);
    setState(() {
      _testing = true;
      _urlError = null;
    });
    final ok = await ref.read(authProvider.notifier).testConnection(baseUrl);
    if (!mounted) return;
    setState(() {
      _testing = false;
      _urlValid = ok;
      _urlError = ok ? null : 'Could not reach that GitLens server.';
    });
    if (ok) _checkAuthOptions(baseUrl);
  }

  Future<void> _demoSignIn() async {
    if (_validateUrl() != null) return;
    final token = _demoToken;
    if (token == null || token.isEmpty) return;
    setState(() {
      _demoSubmitting = true;
      _formError = null;
    });
    await ref
        .read(authProvider.notifier)
        .loginWithToken(normalizeServerUrl(_urlController.text), token);
    if (mounted) setState(() => _demoSubmitting = false);
  }

  Future<void> _tokenLogin() async {
    if (_validateUrl() != null) return;
    if (_tokenController.text.trim().isEmpty) {
      setState(
        () => _formError = 'Paste an API token from your GitLens settings.',
      );
      return;
    }
    setState(() {
      _submitting = true;
      _formError = null;
    });
    await ref
        .read(authProvider.notifier)
        .loginWithToken(
          normalizeServerUrl(_urlController.text),
          _tokenController.text.trim(),
        );
    if (mounted) setState(() => _submitting = false);
  }

  Future<void> _oidcLogin() async {
    if (_validateUrl() != null) return;
    final baseUrl = normalizeServerUrl(_urlController.text);
    setState(() {
      _submitting = true;
      _formError = null;
    });
    try {
      final code = await obtainOidcCode(baseUrl);
      if (!mounted) return;
      final session = await ref
          .read(authProvider.notifier)
          .exchangeOidcCode(baseUrl, code);
      if (!mounted) return;
      await ref.read(authProvider.notifier).loginWithOidc(baseUrl, session);
    } on OidcLoginCancelled {
      // The user dismissed the system sign-in sheet; leave the form as-is.
    } on OidcLoginException catch (e) {
      if (mounted) setState(() => _formError = e.message);
    } on ApiException catch (e) {
      if (mounted) {
        setState(() => _formError = oidcExchangeErrorMessage(e.message));
      }
    } catch (_) {
      if (mounted) {
        setState(() => _formError = 'Sign-in did not complete. Try again.');
      }
    } finally {
      if (mounted) setState(() => _submitting = false);
    }
  }

  Future<void> _startPairing() async {
    if (_validateUrl() != null) return;
    final baseUrl = normalizeServerUrl(_urlController.text);
    _pairingGeneration++;
    final generation = _pairingGeneration;
    setState(() {
      _pairingStarting = true;
      _pairingError = null;
      _pairingStatus = null;
      _pairing = null;
    });
    try {
      final started = await DevicePairingProbe.client().start(baseUrl);
      if (!mounted || generation != _pairingGeneration) return;
      setState(() {
        _pairing = started;
        _pairingStarting = false;
        _pairingStatus = 'Waiting for approval…';
      });
      unawaited(_runPairingPolling(baseUrl, started, generation));
    } on DevicePairingException catch (e) {
      if (!mounted || generation != _pairingGeneration) return;
      setState(() {
        _pairingStarting = false;
        _pairingError = e.message;
      });
    } catch (_) {
      if (!mounted || generation != _pairingGeneration) return;
      setState(() {
        _pairingStarting = false;
        _pairingError =
            'Could not start pairing. Check the server and try again.';
      });
    }
  }

  Future<void> _runPairingPolling(
    String baseUrl,
    DevicePairingStart start,
    int generation,
  ) async {
    var interval = Duration(seconds: start.interval > 0 ? start.interval : 2);
    final deadline = DateTime.now().add(
      Duration(seconds: start.expiresIn > 0 ? start.expiresIn : 600),
    );
    var transientFailures = 0;

    while (mounted && generation == _pairingGeneration) {
      final remaining = deadline.difference(DateTime.now());
      if (remaining <= Duration.zero) {
        _pairingFailed('This code expired. Start a new pairing request.');
        return;
      }
      await _pairingDelay(interval < remaining ? interval : remaining);
      if (!mounted || generation != _pairingGeneration) return;

      final result = await DevicePairingProbe.client().poll(
        baseUrl,
        start.deviceCode,
      );
      if (!mounted || generation != _pairingGeneration) return;

      switch (result) {
        case PairingApproved():
          final ok = await ref
              .read(authProvider.notifier)
              .loginWithToken(baseUrl, result.token);
          if (!mounted) return;
          if (!ok) {
            _pairingFailed(
              ref.read(authProvider).error ??
                  'Sign-in did not complete. Try again.',
            );
            return;
          }
          // The auth state switch replaces this screen with the signed-in app.
          return;
        case PairingPending():
          transientFailures = 0;
          interval = Duration(seconds: result.retryAfterSeconds);
          _setPairingStatus('Waiting for approval…');
        case PairingSlowDown():
          transientFailures = 0;
          interval = Duration(seconds: result.retryAfterSeconds);
          _setPairingStatus('Waiting a little longer before checking again…');
        case PairingAccessDenied():
          _pairingFailed(
            'This sign-in was denied. Start a new pairing request.',
          );
          return;
        case PairingExpired():
          _pairingFailed('This code expired. Start a new pairing request.');
          return;
        case PairingInvalidGrant():
          _pairingFailed(
            'This pairing request is no longer valid. Start again.',
          );
          return;
        case PairingNetworkError():
          transientFailures++;
          final backoffSeconds = transientFailures >= 3
              ? 10
              : (1 << transientFailures) * 2;
          interval = Duration(seconds: backoffSeconds);
          _setPairingStatus('Connection lost. Retrying…');
      }
    }
  }

  void _setPairingStatus(String status) {
    if (!mounted) return;
    setState(() => _pairingStatus = status);
  }

  void _pairingFailed(String message) {
    if (!mounted) return;
    setState(() {
      _pairingError = message;
      _pairingStatus = null;
    });
  }

  void _cancelPairing({bool notify = true}) {
    _pairingGeneration++;
    if (notify && mounted) {
      setState(() {
        _pairing = null;
        _pairingError = null;
        _pairingStatus = null;
        _pairingStarting = false;
      });
    } else {
      _pairing = null;
      _pairingError = null;
      _pairingStatus = null;
      _pairingStarting = false;
    }
  }

  Future<void> _pairingDelay(Duration duration) {
    final override = DevicePairingProbe.delayOverride;
    if (override != null) return override(duration);
    return Future<void>.delayed(duration);
  }

  Future<void> _openPairingBrowser(DevicePairingStart start) async {
    final ok = await DevicePairingProbe.launchUrl(
      Uri.parse(start.verificationUriComplete),
    );
    if (!ok && mounted) {
      setState(() {
        _pairingError =
            'Could not open a browser. Open ${start.verificationUri} and enter the code.';
      });
    }
  }

  Future<void> _copyPairingCode(DevicePairingStart start) async {
    await DevicePairingProbe.copyText(start.userCode);
    if (!mounted) return;
    ScaffoldMessenger.maybeOf(context)
        ?.showSnackBar(const SnackBar(content: Text('Code copied')));
  }

  @override
  void dispose() {
    _pairingGeneration++;
    _debounce?.cancel();
    _urlController.dispose();
    _tokenController.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final auth = ref.watch(authProvider);
    final error =
        _formError ?? (_pairing == null ? _pairingError : null) ?? auth.error;
    final privacyBase = serverUrlError(_urlController.text) == null
        ? normalizeServerUrl(_urlController.text)
        : '';
    return Scaffold(
      body: BrandBackdrop(
        child: SafeArea(
          child: Center(
            child: SingleChildScrollView(
              padding: const EdgeInsets.fromLTRB(22, 30, 22, 26),
              child: ConstrainedBox(
                constraints: const BoxConstraints(maxWidth: 520),
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.stretch,
                  children: [
                    Row(
                      children: [
                        const GitLensMark(size: 58),
                        const SizedBox(width: 14),
                        Column(
                          crossAxisAlignment: CrossAxisAlignment.start,
                          children: const [
                            Text(
                              'GitLens',
                              style: TextStyle(
                                fontSize: 30,
                                fontWeight: FontWeight.w900,
                                letterSpacing: -0.8,
                              ),
                            ),
                            Text(
                              'Your repositories, at a glance',
                              style: TextStyle(
                                color: gitLensMuted,
                                fontSize: 13,
                              ),
                            ),
                          ],
                        ),
                      ],
                    ),
                    const SizedBox(height: 28),
                    const Text(
                      'Connect your server',
                      style: TextStyle(
                        fontSize: 22,
                        fontWeight: FontWeight.w800,
                        letterSpacing: -0.4,
                      ),
                    ),
                    const SizedBox(height: 6),
                    const Text(
                      'Use the default instance below, or enter another self-hosted GitLens server.',
                      style: TextStyle(color: gitLensMuted, height: 1.45),
                    ),
                    const SizedBox(height: 20),
                    Card(
                      child: Padding(
                        padding: const EdgeInsets.all(18),
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.stretch,
                          children: [
                            TextField(
                              controller: _urlController,
                              keyboardType: TextInputType.url,
                              autocorrect: false,
                              textInputAction: TextInputAction.next,
                              onChanged: _onUrlChanged,
                              decoration: InputDecoration(
                                labelText: 'Server URL',
                                hintText: 'https://gitlens.example.com',
                                prefixIcon: const Icon(Icons.dns_outlined),
                                errorText: _urlError,
                                helperText:
                                    'Prefilled with the default instance',
                                suffixIcon: _urlValid
                                    ? const Icon(
                                        Icons.check_circle,
                                        color: gitLensGreen,
                                      )
                                    : null,
                              ),
                            ),
                            const SizedBox(height: 12),
                            OutlinedButton.icon(
                              onPressed: _testing ? null : _testConnection,
                              icon: _testing
                                  ? const SizedBox(
                                      width: 15,
                                      height: 15,
                                      child: CircularProgressIndicator(
                                        strokeWidth: 2,
                                      ),
                                    )
                                  : const Icon(Icons.wifi_tethering, size: 18),
                              label: Text(
                                _testing ? 'Testing…' : 'Test connection',
                              ),
                            ),
                            if (_checking) ...[
                              const SizedBox(height: 10),
                              const Row(
                                children: [
                                  SizedBox(
                                    width: 14,
                                    height: 14,
                                    child: CircularProgressIndicator(
                                      strokeWidth: 2,
                                    ),
                                  ),
                                  SizedBox(width: 8),
                                  Text(
                                    'Checking sign-in options…',
                                    style: TextStyle(
                                      fontSize: 12,
                                      color: gitLensMuted,
                                    ),
                                  ),
                                ],
                              ),
                            ],
                          ],
                        ),
                      ),
                    ),
                    if (_oidcEnabled) ...[
                      const SizedBox(height: 14),
                      FilledButton.icon(
                        onPressed: (_submitting || _demoSubmitting)
                            ? null
                            : _oidcLogin,
                        style: FilledButton.styleFrom(
                          backgroundColor: gitLensGreen,
                          foregroundColor: gitLensBackground,
                          padding: const EdgeInsets.symmetric(vertical: 14),
                        ),
                        icon: const Icon(Icons.shield_outlined, size: 19),
                        label: const Text(
                          'Sign in with SSO',
                          style: TextStyle(fontWeight: FontWeight.w700),
                        ),
                      ),
                      const SizedBox(height: 6),
                      const Text(
                        'Opens your identity provider in the system browser.',
                        textAlign: TextAlign.center,
                        style: TextStyle(fontSize: 11.5, color: gitLensMuted),
                      ),
                    ],
                    if (_demoEnabled &&
                        _demoToken != null &&
                        _demoToken!.isNotEmpty) ...[
                      const SizedBox(height: 14),
                      Tooltip(
                        message: _demoLogin != null
                            ? 'Demo account: ${_demoLogin!}'
                            : 'Shared demo account',
                        child: OutlinedButton.icon(
                          onPressed: (_submitting || _demoSubmitting)
                              ? null
                              : _demoSignIn,
                          style: OutlinedButton.styleFrom(
                            foregroundColor: gitLensGreen,
                            backgroundColor: gitLensGreen.withValues(
                              alpha: 0.1,
                            ),
                            side: const BorderSide(color: gitLensGreen),
                            padding: const EdgeInsets.symmetric(vertical: 14),
                          ),
                          icon: _demoSubmitting
                              ? const SizedBox(
                                  width: 16,
                                  height: 16,
                                  child: CircularProgressIndicator(
                                    strokeWidth: 2,
                                  ),
                                )
                              : const Icon(Icons.science_outlined, size: 19),
                          label: const Text(
                            'Try the demo',
                            style: TextStyle(fontWeight: FontWeight.w700),
                          ),
                        ),
                      ),
                      const SizedBox(height: 6),
                      const Text(
                        'Shared demo account with sample repositories. No GitHub login is needed.',
                        textAlign: TextAlign.center,
                        style: TextStyle(
                          fontSize: 11.5,
                          color: gitLensMuted,
                          height: 1.35,
                        ),
                      ),
                    ],
                    const SizedBox(height: 14),
                    OutlinedButton.icon(
                      onPressed:
                          (_submitting ||
                              _demoSubmitting ||
                              _pairingStarting ||
                              _pairing != null)
                          ? null
                          : _startPairing,
                      style: OutlinedButton.styleFrom(
                        padding: const EdgeInsets.symmetric(vertical: 14),
                      ),
                      icon: _pairingStarting
                          ? const SizedBox(
                              width: 16,
                              height: 16,
                              child: CircularProgressIndicator(strokeWidth: 2),
                            )
                          : const Icon(Icons.link_outlined, size: 19),
                      label: Text(
                        _pairingStarting
                            ? 'Starting pairing…'
                            : 'Sign in with code',
                        style: const TextStyle(fontWeight: FontWeight.w700),
                      ),
                    ),
                    if (_pairing != null) ...[
                      const SizedBox(height: 12),
                      Card(
                        child: Padding(
                          padding: const EdgeInsets.all(18),
                          child: Column(
                            crossAxisAlignment: CrossAxisAlignment.stretch,
                            children: [
                              const Text(
                                'Pair this device',
                                style: TextStyle(
                                  fontSize: 16,
                                  fontWeight: FontWeight.w800,
                                ),
                              ),
                              const SizedBox(height: 8),
                              Text.rich(
                                TextSpan(
                                  style: const TextStyle(
                                    color: gitLensMuted,
                                    fontSize: 12.5,
                                    height: 1.4,
                                  ),
                                  children: [
                                    const TextSpan(
                                      text: 'On a signed-in phone or computer, open ',
                                    ),
                                    TextSpan(
                                      text: _pairing!.verificationUri,
                                      style: const TextStyle(
                                        color: Colors.white,
                                        fontWeight: FontWeight.w600,
                                      ),
                                    ),
                                    const TextSpan(
                                      text: ' and enter this code:',
                                    ),
                                  ],
                                ),
                              ),
                              const SizedBox(height: 14),
                              Container(
                                padding: const EdgeInsets.symmetric(
                                  vertical: 16,
                                  horizontal: 10,
                                ),
                                decoration: BoxDecoration(
                                  color: gitLensSurfaceRaised,
                                  borderRadius: BorderRadius.circular(12),
                                  border: Border.all(
                                    color: gitLensGreen.withValues(alpha: 0.4),
                                  ),
                                ),
                                child: SelectableText(
                                  _pairing!.displayCode,
                                  textAlign: TextAlign.center,
                                  style: const TextStyle(
                                    fontSize: 38,
                                    fontWeight: FontWeight.w800,
                                    letterSpacing: 6,
                                    fontFamily: 'monospace',
                                    color: Colors.white,
                                  ),
                                ),
                              ),
                              if (_pairingStatus != null) ...[
                                const SizedBox(height: 10),
                                Row(
                                  mainAxisAlignment: MainAxisAlignment.center,
                                  children: [
                                    const SizedBox(
                                      width: 12,
                                      height: 12,
                                      child: CircularProgressIndicator(
                                        strokeWidth: 2,
                                      ),
                                    ),
                                    const SizedBox(width: 8),
                                    Flexible(
                                      child: Text(
                                        _pairingStatus!,
                                        textAlign: TextAlign.center,
                                        style: const TextStyle(
                                          fontSize: 12,
                                          color: gitLensMuted,
                                        ),
                                      ),
                                    ),
                                  ],
                                ),
                              ],
                              if (_pairingError != null) ...[
                                const SizedBox(height: 10),
                                Text(
                                  _pairingError!,
                                  textAlign: TextAlign.center,
                                  style: const TextStyle(
                                    color: Color(0xFFFFA198),
                                    fontSize: 12.5,
                                    height: 1.35,
                                  ),
                                ),
                              ],
                              const SizedBox(height: 14),
                              Row(
                                children: [
                                  Expanded(
                                    child: FilledButton.icon(
                                      onPressed: () =>
                                          _openPairingBrowser(_pairing!),
                                      style: FilledButton.styleFrom(
                                        backgroundColor: gitLensGreen,
                                        foregroundColor: gitLensBackground,
                                      ),
                                      icon: const Icon(
                                        Icons.open_in_browser,
                                        size: 17,
                                      ),
                                      label: const Text('Open browser'),
                                    ),
                                  ),
                                  const SizedBox(width: 8),
                                  Expanded(
                                    child: OutlinedButton.icon(
                                      onPressed: () =>
                                          _copyPairingCode(_pairing!),
                                      icon: const Icon(Icons.copy, size: 16),
                                      label: const Text('Copy code'),
                                    ),
                                  ),
                                ],
                              ),
                              const SizedBox(height: 8),
                              TextButton(
                                onPressed: _cancelPairing,
                                child: const Text('Cancel'),
                              ),
                            ],
                          ),
                        ),
                      ),
                    ],
                    const SizedBox(height: 18),
                    const Row(
                      children: [
                        Expanded(child: Divider()),
                        Padding(
                          padding: EdgeInsets.symmetric(horizontal: 12),
                          child: Text(
                            'or use an API token',
                            style: TextStyle(color: gitLensMuted, fontSize: 12),
                          ),
                        ),
                        Expanded(child: Divider()),
                      ],
                    ),
                    const SizedBox(height: 18),
                    Card(
                      child: Padding(
                        padding: const EdgeInsets.all(18),
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.stretch,
                          children: [
                            TextField(
                              controller: _tokenController,
                              obscureText: _obscureToken,
                              autocorrect: false,
                              enableSuggestions: false,
                              decoration: InputDecoration(
                                labelText: 'Personal API token',
                                hintText: 'glt_…',
                                prefixIcon: const Icon(Icons.key_outlined),
                                suffixIcon: IconButton(
                                  onPressed: () => setState(
                                    () => _obscureToken = !_obscureToken,
                                  ),
                                  icon: Icon(
                                    _obscureToken
                                        ? Icons.visibility_outlined
                                        : Icons.visibility_off_outlined,
                                  ),
                                ),
                              ),
                              onSubmitted: (_) => _tokenLogin(),
                            ),
                            const SizedBox(height: 12),
                            FilledButton.icon(
                              onPressed: (_submitting || _demoSubmitting)
                                  ? null
                                  : _tokenLogin,
                              style: FilledButton.styleFrom(
                                backgroundColor: gitLensSurfaceRaised,
                                foregroundColor: Colors.white,
                                padding: const EdgeInsets.symmetric(
                                  vertical: 14,
                                ),
                              ),
                              icon: _submitting
                                  ? const SizedBox(
                                      width: 16,
                                      height: 16,
                                      child: CircularProgressIndicator(
                                        strokeWidth: 2,
                                      ),
                                    )
                                  : const Icon(Icons.login, size: 18),
                              label: Text(
                                _submitting ? 'Signing in…' : 'Sign in',
                              ),
                            ),
                            const SizedBox(height: 8),
                            const Text(
                              'Create a token in GitLens under Settings → API tokens.',
                              style: TextStyle(
                                fontSize: 11.5,
                                color: gitLensMuted,
                                height: 1.35,
                              ),
                            ),
                          ],
                        ),
                      ),
                    ),
                    if (error != null) ...[
                      const SizedBox(height: 14),
                      Container(
                        padding: const EdgeInsets.all(12),
                        decoration: BoxDecoration(
                          color: const Color(0xFFF85149).withValues(alpha: 0.1),
                          borderRadius: BorderRadius.circular(12),
                          border: Border.all(
                            color: const Color(0xFFF85149)
                                .withValues(alpha: 0.35),
                          ),
                        ),
                        child: Text(
                          error,
                          style: const TextStyle(
                            color: Color(0xFFFFA198),
                            fontSize: 12.5,
                            height: 1.35,
                          ),
                        ),
                      ),
                    ],
                    const SizedBox(height: 24),
                    const Text(
                      'GitLens never sends your credentials anywhere except the server you enter.',
                      textAlign: TextAlign.center,
                      style: TextStyle(
                        fontSize: 11,
                        color: gitLensMuted,
                        height: 1.4,
                      ),
                    ),
                    const SizedBox(height: 14),
                    const Text(
                      'By continuing you agree to the privacy policy and terms of the server you connect to.',
                      textAlign: TextAlign.center,
                      style: TextStyle(
                        fontSize: 11,
                        color: gitLensMuted,
                        height: 1.4,
                      ),
                    ),
                    if (privacyBase.isNotEmpty) ...[
                      const SizedBox(height: 4),
                      SelectableText(
                        '$privacyBase/privacy\n$privacyBase/terms',
                        textAlign: TextAlign.center,
                        style: const TextStyle(
                          fontSize: 10.5,
                          color: gitLensMuted,
                          height: 1.4,
                        ),
                      ),
                    ],
                  ],
                ),
              ),
            ),
          ),
        ),
      ),
    );
  }
}

/// Indirection around the pairing client, browser launcher, clipboard and
/// polling delay so widget tests stay offline and deterministic.
class DevicePairingProbe {
  static DevicePairingClient? clientOverride;
  static Future<bool> Function(Uri url)? launchOverride;
  static Future<void> Function(String text)? copyOverride;
  static Future<void> Function(Duration duration)? delayOverride;

  static DevicePairingClient client() =>
      clientOverride ?? DevicePairingClient();

  static Future<bool> launchUrl(Uri url) {
    final custom = launchOverride;
    if (custom != null) return custom(url);
    return launchUrlExternal(url);
  }

  static Future<void> copyText(String text) {
    final custom = copyOverride;
    if (custom != null) return custom(text);
    return Clipboard.setData(ClipboardData(text: text));
  }
}

Future<bool> launchUrlExternal(Uri url) {
  return launcher.launchUrl(url, mode: launcher.LaunchMode.externalApplication);
}

/// Small indirection keeps the API dependency out of the widget while letting
/// tests override the probe if needed.
class ApiClientOidcProbe {
  /// Tests can override the network probe so the onboarding widget stays
  /// deterministic and offline.
  static Future<bool> Function(WidgetRef ref, String baseUrl)? override;

  static Future<bool> oidcEnabled(WidgetRef ref, String baseUrl) async {
    final custom = override;
    if (custom != null) return custom(ref, baseUrl);
    return ref.read(authProvider.notifier).oidcEnabled(baseUrl);
  }
}

/// Mirrors [ApiClientOidcProbe] for the public demo account so widget tests can
/// keep onboarding fully offline.
class ApiClientDemoProbe {
  static Future<PublicAuthConfig> Function(WidgetRef ref, String baseUrl)?
  override;

  static Future<PublicAuthConfig> config(WidgetRef ref, String baseUrl) async {
    final custom = override;
    if (custom != null) return custom(ref, baseUrl);
    return ApiClient.publicConfigAt(baseUrl);
  }
}
