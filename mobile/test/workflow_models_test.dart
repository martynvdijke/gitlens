import 'package:flutter_test/flutter_test.dart';
import 'package:gitlens/core/models.dart';

void main() {
  group('FeedPayload', () {
    test('parses repo and repos with defaults', () {
      final payload = FeedPayload.fromJson({
        'groups': [],
        'count': 0,
        'since': '7d',
        'types': 'all',
        'repo': 'acme/app',
        'repos': ['acme/app', 'acme/lib'],
      });
      expect(payload.repo, 'acme/app');
      expect(payload.repos, ['acme/app', 'acme/lib']);

      final legacy = FeedPayload.fromJson({'groups': [], 'count': 0});
      expect(legacy.repo, '');
      expect(legacy.repos, isEmpty);
    });
  });

  group('WorkflowDispatchOutcome', () {
    test('parses results and summarizes', () {
      final outcome = WorkflowDispatchOutcome.fromJson({
        'error': '',
        'results': [
          {
            'full_name': 'acme/app',
            'provider': 'github',
            'ref': 'main',
            'status': 'dispatched',
            'message': 'ok',
          },
          {
            'full_name': 'acme/lib',
            'provider': 'github',
            'ref': 'main',
            'status': 'failed',
            'message': 'permission denied',
          },
          {
            'full_name': 'acme/skip',
            'provider': 'github',
            'ref': 'main',
            'status': 'skipped',
            'message': 'no workflow',
          },
        ],
        'total': 3,
        'succeeded': 1,
        'failed': 1,
        'skipped': 1,
      });
      expect(outcome.ok, isFalse);
      expect(outcome.results, hasLength(3));
      expect(outcome.results.first.fullName, 'acme/app');
      expect(outcome.results.first.status, 'dispatched');
      expect(
        outcome.summary,
        'Dispatched to 1 of 3 repositories. 1 failed. 1 skipped.',
      );
    });

    test('returns error as summary', () {
      final outcome = WorkflowDispatchOutcome.fromJson({
        'error': 'workflow is required',
        'results': [],
        'total': 0,
        'succeeded': 0,
        'failed': 0,
        'skipped': 0,
      });
      expect(outcome.ok, isFalse);
      expect(outcome.summary, 'workflow is required');
    });

    test('ok when nothing failed', () {
      final outcome = WorkflowDispatchOutcome.fromJson({
        'error': '',
        'results': [],
        'total': 1,
        'succeeded': 1,
        'failed': 0,
        'skipped': 0,
      });
      expect(outcome.ok, isTrue);
      expect(outcome.summary, 'Dispatched to 1 of 1 repositories.');
    });
  });
}
