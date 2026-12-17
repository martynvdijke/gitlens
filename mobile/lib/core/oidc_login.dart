import 'package:flutter/services.dart';
import 'package:flutter_web_auth_2/flutter_web_auth_2.dart';

/// Scheme and host the Android app registers for the OIDC callback
/// (`gitlens://auth?code=...` or `gitlens://auth?error=...`).
const oidcCallbackScheme = 'gitlens';
const oidcCallbackHost = 'auth';

/// Matches [FlutterWebAuth2.authenticate] with named parameters so tests can
/// substitute a deterministic callback without touching platform channels.
typedef OidcAuthenticate =
    Future<String> Function({
      required String url,
      required String callbackUrlScheme,
    });

class OidcLoginException implements Exception {
  const OidcLoginException(this.message);

  final String message;

  @override
  String toString() => message;
}

/// Thrown when the user closes the browser sheet without finishing sign-in.
class OidcLoginCancelled implements Exception {
  const OidcLoginCancelled();
}

String oidcLoginUrl(String baseUrl) {
  var base = baseUrl.trim();
  while (base.endsWith('/')) {
    base = base.substring(0, base.length - 1);
  }
  return '$base/api/auth/oidc/login?mobile=1';
}

String oidcCallbackErrorMessage(String code) {
  switch (code) {
    case 'oidc_disabled':
      return 'Single sign-on is not enabled on this server.';
    case 'invalid_state':
      return 'Sign-in could not be verified. Please try again.';
    case 'oidc_discovery_failed':
      return 'The sign-in provider could not be reached.';
    case 'missing_code':
      return 'The sign-in provider did not return a code.';
    case 'code_exchange_failed':
      return 'The sign-in provider rejected the login.';
    case 'no_id_token':
    case 'invalid_id_token':
    case 'invalid_claims':
    case 'invalid_nonce':
      return 'The sign-in response could not be verified.';
    case 'verified_email_required':
      return 'Your SSO account needs a verified email address.';
    case 'user_provisioning_failed':
      return 'Your account could not be created or linked.';
    case 'mobile_code_failed':
      return 'Sign-in could not be handed to the app. Please try again.';
    default:
      return 'Sign-in failed ($code). Please try again.';
  }
}

String oidcExchangeErrorMessage(String message) {
  switch (message) {
    case 'invalid_code':
      return 'The sign-in code was not accepted. Please try again.';
    case 'inactive_user':
      return 'That SSO account is not active on this server.';
    case 'session_error':
    case 'server_error':
      return 'Sign-in could not be completed. Please try again.';
    default:
      return message;
  }
}

/// Validates the `gitlens://auth` callback URI and extracts the one-time
/// exchange code or surfaces the server's error message.
String parseOidcCallback(String raw) {
  final uri = Uri.tryParse(raw);
  if (uri == null ||
      uri.scheme != oidcCallbackScheme ||
      uri.host != oidcCallbackHost) {
    throw const OidcLoginException(
      'The sign-in response was not understood. Please try again.',
    );
  }
  final error = uri.queryParameters['error'];
  if (error != null && error.isNotEmpty) {
    throw OidcLoginException(oidcCallbackErrorMessage(error));
  }
  final code = uri.queryParameters['code'];
  if (code == null || code.isEmpty) {
    throw const OidcLoginException(
      'Sign-in did not return a code. Please try again.',
    );
  }
  return code;
}

/// Opens the server's OIDC login in the system browser (Custom Tab) with the
/// `mobile=1` handoff flag and returns the one-time code from the callback.
Future<String> obtainOidcCode(
  String baseUrl, {
  OidcAuthenticate? authenticate,
}) async {
  final auth =
      authenticate ??
      ({required String url, required String callbackUrlScheme}) =>
          FlutterWebAuth2.authenticate(
            url: url,
            callbackUrlScheme: callbackUrlScheme,
          );
  try {
    final result = await auth(
      url: oidcLoginUrl(baseUrl),
      callbackUrlScheme: oidcCallbackScheme,
    );
    return parseOidcCallback(result);
  } on OidcLoginException {
    rethrow;
  } on PlatformException catch (e) {
    if (e.code == 'CANCELED') throw const OidcLoginCancelled();
    throw const OidcLoginException(
      'Sign-in could not be completed. Please try again.',
    );
  } catch (_) {
    throw const OidcLoginException(
      'Sign-in could not be completed. Please try again.',
    );
  }
}
