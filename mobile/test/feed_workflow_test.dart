import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:gitlens/core/api_client.dart';
import 'package:gitlens/core/auth.dart';
import 'package:gitlens/core/models.dart';
import 'package:gitlens/core/storage.dart';
import 'package:gitlens/features/feed/feed_screen.dart';
import 'package:gitlens/ui/theme.dart';
import 'package:gitlens/ui/widgets.dart';

class _FakeApiClient extends ApiClient {
  _FakeApiClient()
    : super(baseUrl: 'http://localhost', storage: StorageService());

  final feedCalls = <({String since, String types, String repo})>[];
  final dispatchCalls =
      <({String workflow, String ref, String inputs, List<int> repoIds})>[];

  int reposCalls = 0;
  int renovateAllCalls = 0;

  List<Repository> repoList = const [];
  Object? reposError;
  FeedPayload Function(String since, String types, String repo)? feedBuilder;
  WorkflowDispatchOutcome renovateAllOutcome = const WorkflowDispatchOutcome();
  Object? renovateAllError;
  WorkflowDispatchOutcome Function(
    String workflow,
    String ref,
    String inputs,
    List<int> repoIds,
  )?
  dispatchHandler;
  Object? dispatchError;

  @override
  Future<FeedPayload> feed({
    String since = '7d',
    String types = 'all',
    String repo = '',
  }) async {
    feedCalls.add((since: since, types: types, repo: repo));
    final builder = feedBuilder;
    if (builder == null) {
      return FeedPayload(
        groups: const [],
        count: 0,
        since: since,
        types: types,
        repo: repo,
        repos: const [],
      );
    }
    return builder(since, types, repo);
  }

  @override
  Future<ReposPayload> repos({String? query, String? sort}) async {
    reposCalls++;
    final failure = reposError;
    if (failure != null) throw failure;
    return ReposPayload(repos: repoList);
  }

  @override
  Future<WorkflowDispatchOutcome> renovateAll() async {
    renovateAllCalls++;
    final failure = renovateAllError;
    if (failure != null) throw failure;
    return renovateAllOutcome;
  }

  @override
  Future<WorkflowDispatchOutcome> dispatchWorkflow({
    required String workflow,
    String ref = '',
    String inputs = '',
    required List<int> repoIds,
  }) async {
    dispatchCalls.add((
      workflow: workflow,
      ref: ref,
      inputs: inputs,
      repoIds: List<int>.from(repoIds),
    ));
    final failure = dispatchError;
    if (failure != null) throw failure;
    final handler = dispatchHandler;
    if (handler != null) {
      return handler(workflow, ref, inputs, repoIds);
    }
    return const WorkflowDispatchOutcome();
  }
}

Repository _repo({
  required int id,
  required String fullName,
  String provider = 'github',
}) {
  final parts = fullName.split('/');
  return Repository(
    id: id,
    owner: parts.first,
    name: parts.last,
    fullName: fullName,
    description: '',
    htmlUrl: '',
    language: 'Dart',
    provider: provider,
    workflowStatus: 'success',
    latestCommitMessage: '',
    latestReleaseTag: '',
    releaseCount: 0,
    featCount: 0,
    fixCount: 0,
    docsCount: 0,
    choreCount: 0,
    otherCommitCount: 0,
    openPrCount: 0,
    pullRequests: const [],
    syncedAt: null,
    backfillStatus: '',
  );
}

FeedEvent _event(String type, String title, {String repoFull = 'acme/api'}) {
  return FeedEvent(
    type: type,
    title: title,
    url: 'https://example.com',
    timestamp: DateTime.now(),
    repoFull: repoFull,
    metadata: '',
  );
}

FeedPayload _payload({
  required List<FeedEvent> events,
  List<String> repos = const ['acme/api', 'acme/web'],
}) {
  return FeedPayload(
    groups: events.isEmpty
        ? const []
        : [FeedGroup(date: 'Today', events: events)],
    count: events.length,
    since: '7d',
    types: 'all',
    repo: '',
    repos: repos,
  );
}

Widget _app(_FakeApiClient api) {
  return ProviderScope(
    overrides: [apiClientProvider.overrideWithValue(api)],
    child: MaterialApp(
      theme: buildGitLensTheme(),
      home: const Scaffold(body: FeedScreen()),
    ),
  );
}

Future<void> _ensureVisible(WidgetTester tester, Finder finder) async {
  await tester.ensureVisible(finder);
  await tester.pumpAndSettle();
}

void main() {
  testWidgets('filters call feed and preserve failed-then-release order', (
    tester,
  ) async {
    final api = _FakeApiClient()
      ..repoList = [
        _repo(id: 1, fullName: 'acme/api'),
        _repo(id: 2, fullName: 'acme/web'),
      ]
      ..feedBuilder = (since, types, repo) {
        final unfiltered = since == '7d' && types == 'all' && repo.isEmpty;
        return _payload(
          events: unfiltered
              ? [
                  _event('workflow_failure', 'Deploy failed'),
                  _event('release', 'v2.0.0'),
                ]
              : const [],
        );
      };

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    expect(api.feedCalls.single, (since: '7d', types: 'all', repo: ''));
    expect(find.text('Deploy failed'), findsOneWidget);
    expect(find.text('v2.0.0'), findsOneWidget);
    expect(
      tester.getTopLeft(find.text('Deploy failed')).dy,
      lessThan(tester.getTopLeft(find.text('v2.0.0')).dy),
      reason: 'backend failed-runs-first order is rendered as returned',
    );

    // Repository filter.
    await _ensureVisible(tester, find.text('All repositories'));
    await tester.tap(find.text('All repositories'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('acme/web').last);
    await tester.pumpAndSettle();

    expect(api.feedCalls.last, (since: '7d', types: 'all', repo: 'acme/web'));
    expect(find.text('No matching activity'), findsOneWidget);
    expect(find.text('Clear filters'), findsOneWidget);

    // Time range filter keeps the repository selection.
    await _ensureVisible(tester, find.text('30 days'));
    await tester.tap(find.text('30 days'));
    await tester.pumpAndSettle();
    expect(api.feedCalls.last, (since: '30d', types: 'all', repo: 'acme/web'));

    // Event type filter keeps repo and since.
    await _ensureVisible(tester, find.text('All events'));
    await tester.tap(find.text('All events'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Build failures'));
    await tester.pumpAndSettle();
    expect(api.feedCalls.last, (
      since: '30d',
      types: 'workflow_failure',
      repo: 'acme/web',
    ));

    // Clearing resets every filter and reloads the full feed.
    await tester.tap(find.text('Clear filters'));
    await tester.pumpAndSettle();
    expect(api.feedCalls.last, (since: '7d', types: 'all', repo: ''));
    expect(find.text('Deploy failed'), findsOneWidget);
    expect(find.text('v2.0.0'), findsOneWidget);
  });

  testWidgets('Run workflow sheet runs Renovate and shows per-repo results', (
    tester,
  ) async {
    final api = _FakeApiClient();
    api.feedBuilder = (_, _, _) => _payload(events: const []);
    api.repoList = [
      _repo(id: 1, fullName: 'acme/api'),
      _repo(id: 2, fullName: 'acme/legacy', provider: 'forgejo'),
    ];
    api.renovateAllOutcome = const WorkflowDispatchOutcome(
      results: [
        WorkflowDispatchResult(
          fullName: 'acme/api',
          provider: 'github',
          ref: 'main',
          status: 'success',
          message: 'Workflow run queued.',
        ),
        WorkflowDispatchResult(
          fullName: 'acme/legacy',
          provider: 'forgejo',
          ref: 'main',
          status: 'skipped',
          message:
              'Workflow dispatch is not supported for Forgejo repositories.',
        ),
      ],
      total: 2,
      succeeded: 1,
      skipped: 1,
    );

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    await tester.tap(find.byTooltip('Run workflow'));
    await tester.pumpAndSettle();

    expect(find.text('Run workflow'), findsOneWidget);
    expect(api.reposCalls, 1);
    expect(find.text('Forgejo'), findsOneWidget);
    expect(find.text('unsupported'), findsOneWidget);

    await tester.tap(find.text('Run Renovate on all repositories'));
    await tester.pumpAndSettle();

    expect(api.renovateAllCalls, 1);
    expect(find.text('Run Renovate on all repositories'), findsOneWidget);
    expect(
      find.text('Dispatched to 1 of 2 repositories. 1 skipped.'),
      findsOneWidget,
    );
    expect(find.text('Workflow run queued.'), findsOneWidget);
    expect(
      find.text('Workflow dispatch is not supported for Forgejo repositories.'),
      findsOneWidget,
    );

    final successPill = tester.widget<StatusPill>(
      find.widgetWithText(StatusPill, 'success'),
    );
    expect(successPill.color, gitLensGreen);
    final skippedPill = tester.widget<StatusPill>(
      find.widgetWithText(StatusPill, 'skipped'),
    );
    expect(skippedPill.color, gitLensMuted);
  });

  testWidgets('generic dispatch sends form values and shows the outcome', (
    tester,
  ) async {
    final api = _FakeApiClient();
    api.feedBuilder = (_, _, _) => _payload(events: const []);
    api.repoList = [
      _repo(id: 1, fullName: 'acme/api'),
      _repo(id: 2, fullName: 'acme/web'),
      _repo(id: 3, fullName: 'acme/legacy', provider: 'forgejo'),
    ];
    api.dispatchHandler = (workflow, ref, inputs, repoIds) {
      return const WorkflowDispatchOutcome(
        results: [
          WorkflowDispatchResult(
            fullName: 'acme/api',
            provider: 'github',
            ref: 'release',
            status: 'success',
            message: 'Workflow run queued.',
          ),
          WorkflowDispatchResult(
            fullName: 'acme/web',
            provider: 'github',
            ref: 'release',
            status: 'failed',
            message: 'Workflow not found on the default branch. Check the workflow file name.',
          ),
        ],
        total: 2,
        succeeded: 1,
        failed: 1,
      );
    };

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    await tester.tap(find.byTooltip('Run workflow'));
    await tester.pumpAndSettle();

    final workflowField = find.byKey(const Key('workflow-file-field'));
    await _ensureVisible(tester, workflowField);
    await tester.enterText(workflowField, 'deploy.yml');

    final refField = find.byKey(const Key('workflow-ref-field'));
    await _ensureVisible(tester, refField);
    await tester.enterText(refField, 'release');

    final inputsField = find.byKey(const Key('workflow-inputs-field'));
    await _ensureVisible(tester, inputsField);
    await tester.enterText(inputsField, '{"env":"prod"}');

    final forgejoTile = find.byKey(const ValueKey('repo-3'));
    await _ensureVisible(tester, forgejoTile);
    expect(find.text('unsupported'), findsOneWidget);
    expect(tester.widget<CheckboxListTile>(forgejoTile).onChanged, isNull);

    final selectAll = find.text('Select all');
    await _ensureVisible(tester, selectAll);
    await tester.tap(selectAll);
    await tester.pumpAndSettle();
    expect(find.text('2 selected'), findsOneWidget);

    final dispatchButton = find.byKey(const Key('dispatch-workflow-button'));
    await _ensureVisible(tester, dispatchButton);
    await tester.tap(dispatchButton);
    await tester.pumpAndSettle();

    expect(api.dispatchCalls, hasLength(1));
    final call = api.dispatchCalls.single;
    expect(call.workflow, 'deploy.yml');
    expect(call.ref, 'release');
    expect(call.inputs, '{"env":"prod"}');
    expect(call.repoIds, [1, 2]);

    expect(
      find.text('Dispatched to 1 of 2 repositories. 1 failed.'),
      findsOneWidget,
    );
    expect(
      find.text(
        'Workflow not found on the default branch. Check the workflow file name.',
      ),
      findsOneWidget,
    );

    final successPill = tester.widget<StatusPill>(
      find.widgetWithText(StatusPill, 'success'),
    );
    expect(successPill.color, gitLensGreen);
    final failedPill = tester.widget<StatusPill>(
      find.widgetWithText(StatusPill, 'failed'),
    );
    expect(failedPill.color, const Color(0xFFF85149));
    expect(
      tester.widget<FilledButton>(dispatchButton).onPressed,
      isNotNull,
      reason: 'button is re-enabled for a retry and the sheet stays open',
    );
  });

  testWidgets('generic dispatch validates fields and shows API errors inline', (
    tester,
  ) async {
    final api = _FakeApiClient();
    api.feedBuilder = (_, _, _) => _payload(events: const []);
    api.repoList = [_repo(id: 1, fullName: 'acme/api')];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    await tester.tap(find.byTooltip('Run workflow'));
    await tester.pumpAndSettle();

    final workflowField = find.byKey(const Key('workflow-file-field'));
    await _ensureVisible(tester, workflowField);
    await tester.enterText(workflowField, '');

    final dispatchButton = find.byKey(const Key('dispatch-workflow-button'));
    await _ensureVisible(tester, dispatchButton);
    await tester.tap(dispatchButton);
    await tester.pumpAndSettle();

    expect(api.dispatchCalls, isEmpty);
    expect(
      find.text('Enter a workflow file, for example renovate.yml.'),
      findsOneWidget,
    );
    expect(find.text('Select at least one repository.'), findsOneWidget);

    await _ensureVisible(tester, workflowField);
    await tester.enterText(workflowField, 'ci.yml');
    await _ensureVisible(tester, dispatchButton);
    await tester.tap(dispatchButton);
    await tester.pumpAndSettle();
    expect(api.dispatchCalls, isEmpty);

    final tile = find.byKey(const ValueKey('repo-1'));
    await _ensureVisible(tester, tile);
    await tester.tap(tile);
    await tester.pumpAndSettle();

    api.dispatchError = ApiException('Server rejected the workflow.');
    await _ensureVisible(tester, dispatchButton);
    await tester.tap(dispatchButton);
    await tester.pumpAndSettle();

    expect(api.dispatchCalls, hasLength(1));
    expect(find.text('Server rejected the workflow.'), findsOneWidget);
    expect(tester.widget<FilledButton>(dispatchButton).onPressed, isNotNull);
  });

  testWidgets('small phones render the workflow sheet without overflow', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(320, 568);
    tester.view.devicePixelRatio = 1.0;
    addTearDown(tester.view.resetPhysicalSize);
    addTearDown(tester.view.resetDevicePixelRatio);

    final api = _FakeApiClient();
    api.feedBuilder = (_, _, _) => _payload(events: const []);
    api.repoList = [
      _repo(id: 1, fullName: 'acme/a-really-long-repository-name'),
      _repo(id: 2, fullName: 'acme/legacy', provider: 'forgejo'),
    ];

    await tester.pumpWidget(_app(api));
    await tester.pumpAndSettle();

    await tester.tap(find.byTooltip('Run workflow'));
    await tester.pumpAndSettle();

    expect(find.text('Run Renovate on all repositories'), findsOneWidget);
    expect(tester.takeException(), isNull);

    await tester.ensureVisible(
      find.byKey(const Key('dispatch-workflow-button')),
    );
    await tester.pumpAndSettle();
    expect(tester.takeException(), isNull);
  });
}
