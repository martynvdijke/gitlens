import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:gitlens/core/api_client.dart';
import 'package:gitlens/core/auth.dart';
import 'package:gitlens/core/models.dart';
import 'package:gitlens/core/storage.dart';
import 'package:gitlens/features/wrapped/wrapped_screen.dart';
import 'package:gitlens/ui/theme.dart';

class _FakeApiClient extends ApiClient {
  _FakeApiClient({this.byYear = const {}})
      : super(baseUrl: 'http://localhost', storage: StorageService());

  final Map<int, YearStats?> byYear;
  Object? error;
  final requestedYears = <int?>[];

  @override
  Future<YearStats?> yearStats({int? year}) async {
    requestedYears.add(year);
    final failure = error;
    if (failure != null) throw failure;
    return byYear[year];
  }
}

YearStats _statsFor(int year, {int totalCommits = 1234}) {
  return YearStats(
    year: year,
    totalCommits: totalCommits,
    activeDays: 187,
    longestStreak: 21,
    currentStreak: 4,
    monthlyTotals: const [80, 95, 110, 130, 70, 60, 90, 105, 140, 150, 120, 84],
    mostActiveDay: YearMostActiveDay(date: '$year-12-12', count: 37),
    busiestWeekday: 'Wednesday',
    dailyCounts: {
      '$year-01-02': 3,
      '$year-06-15': 12,
      '$year-12-12': 37,
    },
    topRepos: const [
      YearTopRepo(repoId: 1, fullName: 'acme/gitlens', commits: 900),
      YearTopRepo(repoId: 2, fullName: 'acme/api', commits: 334),
    ],
    backfill: const YearBackfill(status: 'running', pending: 1, running: 2, done: 3, error: 4),
  );
}

Widget _appWith(_FakeApiClient api, {int? year = 2026}) {
  return ProviderScope(
    overrides: [apiClientProvider.overrideWithValue(api)],
    child: MaterialApp(
      theme: buildGitLensTheme(),
      home: WrappedScreen(year: year),
    ),
  );
}

void _useSmallPhone(WidgetTester tester) {
  tester.view.physicalSize = const Size(320, 568);
  tester.view.devicePixelRatio = 1.0;
  addTearDown(tester.view.resetPhysicalSize);
  addTearDown(tester.view.resetDevicePixelRatio);
}

void main() {
  testWidgets('walks every slide on a small phone and copies the recap', (tester) async {
    _useSmallPhone(tester);

    String? copiedText;
    TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger.setMockMethodCallHandler(
      SystemChannels.platform,
      (call) async {
        if (call.method == 'Clipboard.setData') {
          copiedText = (call.arguments as Map)['text'] as String?;
        }
        return null;
      },
    );
    addTearDown(() {
      TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
          .setMockMethodCallHandler(SystemChannels.platform, null);
    });

    final api = _FakeApiClient(byYear: {2026: _statsFor(2026)});
    await tester.pumpWidget(_appWith(api));
    await tester.pumpAndSettle();

    expect(find.text('GitLens Wrapped 2026'), findsOneWidget);
    expect(find.text('1,234 commits'), findsOneWidget);
    expect(find.textContaining('Backfilling commit history'), findsOneWidget);

    for (var step = 1; step < 8; step++) {
      await tester.tap(find.text('Next'));
      await tester.pumpAndSettle();
    }

    expect(find.text('Share recap'), findsOneWidget);
    expect(find.text('Back to Metrics'), findsOneWidget);
    expect(find.textContaining('GitLens Wrapped 2026 — 1,234 commits'), findsOneWidget);

    await tester.ensureVisible(find.text('Share recap'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Share recap'));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 300));

    expect(copiedText, isNotNull);
    expect(copiedText, contains('GitLens Wrapped 2026 — 1,234 commits'));
    expect(copiedText, contains('acme/gitlens'));
    expect(copiedText, contains('Peak day: Dec 12 with 37 commits'));
    expect(find.text('Recap copied to clipboard'), findsOneWidget);

    await tester.pump(const Duration(seconds: 3));
  });

  testWidgets('shows the friendly empty state for a year without commits', (tester) async {
    final api = _FakeApiClient(byYear: {2025: null});
    await tester.pumpWidget(_appWith(api, year: 2025));
    await tester.pumpAndSettle();

    expect(find.text('No wrapped yet for 2025'), findsOneWidget);
    expect(find.text('Back to Metrics'), findsOneWidget);
    expect(find.text('Wrapped'), findsOneWidget);
  });

  testWidgets('shows an error with retry and recovers when retried', (tester) async {
    final api = _FakeApiClient(byYear: {2026: _statsFor(2026)})
      ..error = ApiException('Server unavailable');
    await tester.pumpWidget(_appWith(api));
    await tester.pumpAndSettle();

    expect(find.text("Couldn't load Wrapped"), findsOneWidget);
    expect(find.text('Server unavailable'), findsOneWidget);

    api.error = null;
    await tester.tap(find.text('Retry'));
    await tester.pumpAndSettle();

    expect(find.text('GitLens Wrapped 2026'), findsOneWidget);
    expect(api.requestedYears, [2026, 2026]);
  });

  testWidgets('switches years from the top bar and reloads', (tester) async {
    final api = _FakeApiClient(byYear: {
      2026: _statsFor(2026),
      2025: _statsFor(2025, totalCommits: 321),
    });
    await tester.pumpWidget(_appWith(api));
    await tester.pumpAndSettle();

    expect(find.text('GitLens Wrapped 2026'), findsOneWidget);

    await tester.tap(find.byTooltip('Show previous year'));
    await tester.pumpAndSettle();
    expect(find.text('GitLens Wrapped 2025'), findsOneWidget);
    expect(find.text('321 commits'), findsOneWidget);

    await tester.tap(find.byTooltip('Show next year'));
    await tester.pumpAndSettle();
    expect(find.text('GitLens Wrapped 2026'), findsOneWidget);

    expect(api.requestedYears, [2026, 2025, 2026]);
  });
}
