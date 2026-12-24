import 'dart:convert';

import 'package:dio/dio.dart';

import 'server_url.dart';

/// Raised when a pairing request cannot be started or the server response is
/// malformed. Poll failures are returned as typed results instead.
class DevicePairingException implements Exception {
  const DevicePairingException(this.message, {this.statusCode});

  final String message;
  final int? statusCode;

  @override
  String toString() => message;
}

/// Response of `POST /auth/device/start`.
class DevicePairingStart {
  const DevicePairingStart({
    required this.deviceCode,
    required this.userCode,
    required this.verificationUri,
    required this.verificationUriComplete,
    required this.expiresIn,
    required this.interval,
  });

  final String deviceCode;
  final String userCode;
  final String verificationUri;
  final String verificationUriComplete;
  final int expiresIn;
  final int interval;

  /// Grouped form shown in the UI (`K7M-4QX`).
  String get displayCode => formatPairingCode(userCode);

  factory DevicePairingStart.fromJson(Map<String, dynamic> json) {
    final deviceCode = _nonEmpty(json['device_code']);
    final userCode = _normalizeCode(json['user_code']);
    final verificationUri = _nonEmpty(json['verification_uri']);
    if (deviceCode == null || userCode == null || verificationUri == null) {
      throw const DevicePairingException(
        'The server did not return a valid pairing code.',
      );
    }
    final complete =
        _nonEmpty(json['verification_uri_complete']) ??
        '$verificationUri?code=$userCode';
    final expiresIn = _positiveInt(json['expires_in']) ?? 600;
    final interval = _positiveInt(json['interval']) ?? 2;
    return DevicePairingStart(
      deviceCode: deviceCode,
      userCode: userCode,
      verificationUri: verificationUri,
      verificationUriComplete: complete,
      expiresIn: expiresIn,
      interval: interval,
    );
  }
}

/// Formats a six-character code for display as `ABC-DEF`; shorter or
/// non-standard codes are returned untouched.
String formatPairingCode(String code) {
  final normalized = code.trim().toUpperCase();
  if (normalized.length == 6) {
    return '${normalized.substring(0, 3)}-${normalized.substring(3)}';
  }
  return normalized;
}

String? _normalizeCode(Object? value) {
  if (value is! String) return null;
  final normalized = value.replaceAll(RegExp(r'[\s_-]'), '').toUpperCase();
  if (normalized.length != 6) return null;
  return normalized;
}

String? _nonEmpty(Object? value) {
  if (value is! String) return null;
  final trimmed = value.trim();
  return trimmed.isEmpty ? null : trimmed;
}

int? _positiveInt(Object? value) {
  final parsed = value is num ? value.toInt() : int.tryParse('${value ?? ''}');
  if (parsed == null || parsed <= 0) return null;
  return parsed;
}

/// Outcome of a single `POST /auth/device/poll` call.
sealed class DevicePairingPollResult {
  const DevicePairingPollResult();
}

class PairingApproved extends DevicePairingPollResult {
  const PairingApproved({
    required this.token,
    this.tokenType = 'Bearer',
    this.user,
  });

  final String token;
  final String tokenType;
  final Map<String, dynamic>? user;
}

class PairingPending extends DevicePairingPollResult {
  const PairingPending({this.retryAfterSeconds = 2});

  final int retryAfterSeconds;
}

class PairingSlowDown extends DevicePairingPollResult {
  const PairingSlowDown({this.retryAfterSeconds = 5});

  final int retryAfterSeconds;
}

class PairingAccessDenied extends DevicePairingPollResult {
  const PairingAccessDenied();
}

class PairingExpired extends DevicePairingPollResult {
  const PairingExpired();
}

class PairingInvalidGrant extends DevicePairingPollResult {
  const PairingInvalidGrant();
}

class PairingNetworkError extends DevicePairingPollResult {
  const PairingNetworkError(this.message);

  final String message;
}

/// Client for the GitLens 6-character device pairing endpoints.
class DevicePairingClient {
  DevicePairingClient({Dio? dio})
    : _dio =
          dio ??
          Dio(
            BaseOptions(
              connectTimeout: const Duration(seconds: 12),
              receiveTimeout: const Duration(seconds: 25),
              sendTimeout: const Duration(seconds: 15),
              headers: const {'Accept': 'application/json'},
              validateStatus: (_) => true,
            ),
          );

  final Dio _dio;

  Future<DevicePairingStart> start(
    String serverUrl, {
    String? deviceName,
  }) async {
    final base = normalizeServerUrl(serverUrl);
    final Response<dynamic> response;
    try {
      response = await _dio.post<dynamic>(
        '$base/auth/device/start',
        data: {'device_name': deviceName ?? ''},
        options: Options(
          headers: const {'Accept': 'application/json'},
          contentType: Headers.jsonContentType,
          validateStatus: (_) => true,
        ),
      );
    } on DioException catch (e) {
      throw DevicePairingException(_networkMessage(e));
    }
    final data = _decodeMap(response.data);
    final status = response.statusCode ?? 0;
    if (status < 200 || status >= 300) {
      final message =
          _serverMessage(data) ?? 'The server returned HTTP $status.';
      throw DevicePairingException(message, statusCode: status);
    }
    final payload = _unwrapData(data);
    if (payload == null) {
      throw const DevicePairingException(
        'The server did not return a valid pairing code.',
      );
    }
    try {
      return DevicePairingStart.fromJson(payload);
    } on DevicePairingException {
      rethrow;
    } catch (_) {
      throw const DevicePairingException(
        'The server did not return a valid pairing code.',
      );
    }
  }

  Future<DevicePairingPollResult> poll(
    String serverUrl,
    String deviceCode,
  ) async {
    final base = normalizeServerUrl(serverUrl);
    final Response<dynamic> response;
    try {
      response = await _dio.post<dynamic>(
        '$base/auth/device/poll',
        data: {'device_code': deviceCode},
        options: Options(
          headers: const {'Accept': 'application/json'},
          contentType: Headers.jsonContentType,
          validateStatus: (_) => true,
        ),
      );
    } on DioException catch (e) {
      return PairingNetworkError(_networkMessage(e));
    }
    final status = response.statusCode ?? 0;
    final data = _unwrapData(_decodeMap(response.data));
    if (status >= 200 && status < 300) {
      final token = _nonEmpty(data?['token']);
      if (token == null) {
        return const PairingNetworkError(
          'The server sent an unexpected pairing response.',
        );
      }
      final rawUser = data?['user'];
      return PairingApproved(
        token: token,
        tokenType: _nonEmpty(data?['token_type']) ?? 'Bearer',
        user: rawUser is Map ? rawUser.cast<String, dynamic>() : null,
      );
    }
    final error = _nonEmpty(data?['error']) ?? '';
    final retryAfter = _parseIntHeader(response.headers, 'retry-after');
    switch (error) {
      case 'authorization_pending':
        return PairingPending(retryAfterSeconds: retryAfter ?? 2);
      case 'slow_down':
        return PairingSlowDown(retryAfterSeconds: retryAfter ?? 5);
      case 'access_denied':
        return const PairingAccessDenied();
      case 'expired_token':
        return const PairingExpired();
      case 'invalid_grant':
        return const PairingInvalidGrant();
      default:
        final message =
            _serverMessage(data) ?? 'The server returned HTTP $status.';
        return PairingNetworkError(message);
    }
  }
}

Map<String, dynamic>? _decodeMap(dynamic data) {
  dynamic value = data;
  if (value is String && value.trim().isNotEmpty) {
    try {
      value = jsonDecode(value);
    } catch (_) {
      return null;
    }
  }
  if (value is Map) {
    return value.cast<String, dynamic>();
  }
  return null;
}

Map<String, dynamic>? _unwrapData(Map<String, dynamic>? map) {
  if (map == null) return null;
  final nested = map['data'];
  if (nested is Map) return nested.cast<String, dynamic>();
  return map;
}

String? _serverMessage(Map<String, dynamic>? data) {
  if (data == null) return null;
  final description = _nonEmpty(data['error_description']);
  if (description != null) return description;
  return null;
}

int? _parseIntHeader(Headers headers, String name) {
  final values = headers[name];
  if (values == null || values.isEmpty) return null;
  return int.tryParse(values.first.trim());
}

String _networkMessage(DioException e) {
  switch (e.type) {
    case DioExceptionType.connectionTimeout:
    case DioExceptionType.sendTimeout:
    case DioExceptionType.receiveTimeout:
      return 'The server took too long to respond.';
    case DioExceptionType.connectionError:
      return 'Could not reach the server. Check the address and your connection.';
    default:
      return 'Could not reach the server. Retrying…';
  }
}
