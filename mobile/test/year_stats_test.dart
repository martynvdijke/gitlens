import 'package:flutter_test/flutter_test.dart';
import 'package:gitlens/core/models.dart';

void main() {
  group('YearStats', () {
    test('parses the full year-overview/stats payload', () {
      final stats = YearStats.fromJson(const {
        'year': 2026,
        'total_commits': 4321,
        'active_days': 187,
        'most_active_day': {'date': '2026-12-12', 'count': 37},
        'longest_streak': 21,
        'current_streak': 4,
        'busiest_weekday': 'Wednesday',
        'monthly_totals': [80, 95, 110, 130, 70, 60, 90, 105, 140, 150, 120, 84],
        'daily_counts': {'2026-01-02': 3, '2026-12-12': 37},
        'top_repos': [
          {'repo_id': 7, 'full_name': 'acme/gitlens', 'commits': 2500},
          {'repo_id': 9, 'full_name': 'acme/api', 'commits': 800},
        ],
        'backfill': {'status': 'running', 'pending': 1, 'running': 2, 'done': 3, 'error': 4},
      });

      expect(stats.year, 2026);
      expect(stats.totalCommits, 4321);
      expect(stats.activeDays, 187);
      expect(stats.longestStreak, 21);
      expect(stats.currentStreak, 4);
      expect(stats.busiestWeekday, 'Wednesday');
      expect(stats.monthlyTotals, [80, 95, 110, 130, 70, 60, 90, 105, 140, 150, 120, 84]);
      expect(stats.dailyCounts, {'2026-01-02': 3, '2026-12-12': 37});

      expect(stats.mostActiveDay, isNotNull);
      expect(stats.mostActiveDay!.date, '2026-12-12');
      expect(stats.mostActiveDay!.count, 37);

      expect(stats.topRepos, hasLength(2));
      expect(stats.topRepos.first.repoId, 7);
      expect(stats.topRepos.first.fullName, 'acme/gitlens');
      expect(stats.topRepos.first.commits, 2500);
      expect(stats.topRepos.last.repoId, 9);
      expect(stats.topRepos.last.fullName, 'acme/api');
      expect(stats.topRepos.last.commits, 800);

      expect(stats.backfill, isNotNull);
      expect(stats.backfill!.status, 'running');
      expect(stats.backfill!.pending, 1);
      expect(stats.backfill!.running, 2);
      expect(stats.backfill!.done, 3);
      expect(stats.backfill!.error, 4);
      expect(stats.backfill!.isActive, isTrue);
    });

    test('accepts null and missing optional fields', () {
      final stats = YearStats.fromJson({
        'year': 2025,
        'total_commits': 10,
        'active_days': 2,
        'most_active_day': null,
        'longest_streak': 1,
        'current_streak': 0,
        'busiest_weekday': '',
        'monthly_totals': [10],
      });

      expect(stats.year, 2025);
      expect(stats.totalCommits, 10);
      expect(stats.mostActiveDay, isNull);
      expect(stats.busiestWeekday, isEmpty);
      expect(stats.dailyCounts, isEmpty);
      expect(stats.topRepos, isEmpty);
      expect(stats.backfill, isNull);
      expect(stats.monthlyTotals, [10]);
    });

    test('is backwards compatible with an empty JSON object', () {
      final stats = YearStats.fromJson(const {});

      expect(stats.year, 0);
      expect(stats.totalCommits, 0);
      expect(stats.activeDays, 0);
      expect(stats.longestStreak, 0);
      expect(stats.currentStreak, 0);
      expect(stats.monthlyTotals, isEmpty);
      expect(stats.mostActiveDay, isNull);
      expect(stats.busiestWeekday, isEmpty);
      expect(stats.dailyCounts, isEmpty);
      expect(stats.topRepos, isEmpty);
      expect(stats.backfill, isNull);
    });

    test('ignores malformed list entries instead of failing', () {
      final stats = YearStats.fromJson(const {
        'year': 2024,
        'total_commits': 3,
        'monthly_totals': [1, null, 2],
        'top_repos': [
          'not-a-map',
          {'repo_id': 1, 'full_name': 'acme/web', 'commits': 3},
        ],
      });

      expect(stats.monthlyTotals, [1, 0, 2]);
      expect(stats.topRepos, hasLength(1));
      expect(stats.topRepos.single.fullName, 'acme/web');
    });

    test('keeps the original required-argument constructor working', () {
      const stats = YearStats(
        year: 2024,
        totalCommits: 5,
        activeDays: 2,
        longestStreak: 1,
        currentStreak: 1,
        monthlyTotals: [0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 5],
      );

      expect(stats.mostActiveDay, isNull);
      expect(stats.busiestWeekday, '');
      expect(stats.dailyCounts, isEmpty);
      expect(stats.topRepos, isEmpty);
      expect(stats.backfill, isNull);
    });
  });

  group('YearBackfill', () {
    test('is only active while pending or running', () {
      expect(const YearBackfill(status: 'pending').isActive, isTrue);
      expect(const YearBackfill(status: 'running').isActive, isTrue);
      expect(const YearBackfill(status: 'done').isActive, isFalse);
      expect(const YearBackfill(status: 'error').isActive, isFalse);
      expect(const YearBackfill().isActive, isFalse);
    });
  });
}
