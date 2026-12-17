import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:gitlens/core/oidc_login.dart';

void main() {
  group('OIDC browser login URL', () {
    test('builds the mobile handoff URL and trims trailing slashes', () {
      expect(
        oidcLoginUrl('https://gitlens.example.com'),
        'https://gitlens.example.com/api/auth/oidc/login?mobile=1',
      );
      expect(
        oidcLoginUrl('https://gitlens.example.com///'),
        'https://gitlens.example.com/api/auth/oidc/login?mobile=1',
      );
    });
  });

  group('OIDC callback parsing', () {
    test('extracts the one-time exchange code', () {
      expect(parseOidcCallback('gitlens://auth?code=abc-123_XYZ'), 'abc-123_XYZ');
    });

    test('surfaces a URL-encoded server error', () {
      expect(
        () => parseOidcCallback('gitlens://auth?error=verified_email_required'),
        throwsA(
          isA<OidcLoginException>().having(
            (e) => e.message,
            'message',
            'Your SSO account needs a verified email address.',
          ),
        ),
      );
    });

    test('maps all callback errors to friendly messages', () {
      expect(
        oidcCallbackErrorMessage('invalid_state'),
        'Sign-in could not be verified. Please try again.',
      );
      expect(
        oidcCallbackErrorMessage('code_exchange_failed'),
        'The sign-in provider rejected the login.',
      );
      expect(
        oidcCallbackErrorMessage('mobile_code_failed'),
        'Sign-in could not be handed to the app. Please try again.',
      );
      expect(oidcCallbackErrorMessage('custom_error'), contains('custom_error'));
    });

    test('rejects wrong scheme or host, and missing code', () {
      expect(
        () => parseOidcCallback('sandwitches://auth?code=abc'),
        throwsA(isA<OidcLoginException>()),
      );
      expect(
        () => parseOidcCallback('https://example.com/auth?code=abc'),
        throwsA(isA<OidcLoginException>()),
      );
      expect(
        () => parseOidcCallback('gitlens://other?code=abc'),
        throwsA(isA<OidcLoginException>()),
      );
      expect(
        () => parseOidcCallback('gitlens://auth'),
        throwsA(isA<OidcLoginException>()),
      );
    });
  });

  group('obtainOidcCode', () {
    test('passes the mobile URL and callback scheme to the browser', () async {
      String? seenUrl;
      String? seenScheme;
      final code = await obtainOidcCode(
        'https://gitlens.example.com/',
        authenticate: ({required url, required callbackUrlScheme}) async {
          seenUrl = url;
          seenScheme = callbackUrlScheme;
          return 'gitlens://auth?code=one-time-code';
        },
      );
      expect(code, 'one-time-code');
      expect(seenUrl, 'https://gitlens.example.com/api/auth/oidc/login?mobile=1');
      expect(seenScheme, 'gitlens');
    });

    test('maps server error callback to an exception', () async {
      await expectLater(
        obtainOidcCode(
          'https://gitlens.example.com',
          authenticate: ({required url, required callbackUrlScheme}) async =>
              'gitlens://auth?error=invalid_state',
        ),
        throwsA(isA<OidcLoginException>()),
      );
    });

    test('treats CANCELED platform errors as cancellation', () async {
      await expectLater(
        obtainOidcCode(
          'https://gitlens.example.com',
          authenticate: ({required url, required callbackUrlScheme}) async {
            throw PlatformException(code: 'CANCELED');
          },
        ),
        throwsA(isA<OidcLoginCancelled>()),
      );
    });

    test('treats other platform errors as login failures', () async {
      await expectLater(
        obtainOidcCode(
          'https://gitlens.example.com',
          authenticate: ({required url, required callbackUrlScheme}) async {
            throw PlatformException(code: 'FAILED');
          },
        ),
        throwsA(isA<OidcLoginException>()),
      );
    });
  });

  group('exchange error mapping', () {
    test('maps server API errors', () {
      expect(
        oidcExchangeErrorMessage('invalid_code'),
        'The sign-in code was not accepted. Please try again.',
      );
      expect(
        oidcExchangeErrorMessage('inactive_user'),
        'That SSO account is not active on this server.',
      );
      expect(oidcExchangeErrorMessage('Something else'), 'Something else');
    });
  });
}
