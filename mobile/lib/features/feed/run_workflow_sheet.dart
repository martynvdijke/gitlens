import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../core/api_client.dart';
import '../../core/auth.dart';
import '../../core/models.dart';
import '../../ui/theme.dart';
import '../../ui/widgets.dart';

const _danger = Color(0xFFF85149);
const _ink = Color(0xFFE6EDF3);

enum _Busy { none, quick, dispatch }

enum _ActionSource { quick, dispatch }

Color _workflowStatusColor(String status) {
  switch (status.toLowerCase()) {
    case 'success':
    case 'dispatched':
      return gitLensGreen;
    case 'skipped':
      return gitLensMuted;
    case 'failed':
    case 'error':
      return _danger;
    default:
      return gitLensBlue;
  }
}

String _workflowStatusLabel(String status) =>
    status.trim().isEmpty ? 'unknown' : status.trim();

String _providerLabel(String provider) {
  final normalized = provider.trim().toLowerCase();
  if (normalized.isEmpty || normalized == 'github') return 'GitHub';
  if (normalized == 'forgejo') return 'Forgejo';
  return provider;
}

bool _supportsDispatch(Repository repo) {
  final provider = repo.provider.trim().toLowerCase();
  return provider.isEmpty || provider == 'github';
}

/// Bottom sheet for dispatching GitHub Actions workflows across tracked repos.
///
/// Offers a one-tap Renovate run for every repository plus a generic dispatch
/// form. Results stay visible in the sheet so the user can retry or adjust.
class RunWorkflowSheet extends ConsumerStatefulWidget {
  const RunWorkflowSheet({super.key});

  @override
  ConsumerState<RunWorkflowSheet> createState() => _RunWorkflowSheetState();
}

class _RunWorkflowSheetState extends ConsumerState<RunWorkflowSheet> {
  final _workflowController = TextEditingController(text: 'renovate.yml');
  final _refController = TextEditingController();
  final _inputsController = TextEditingController();
  final _outcomeKey = GlobalKey();

  List<Repository> _repos = const [];
  final Set<int> _selected = <int>{};
  bool _reposLoading = true;
  String? _reposError;

  _Busy _busy = _Busy.none;
  String? _error;
  _ActionSource? _errorSource;
  WorkflowDispatchOutcome? _outcome;
  _ActionSource? _outcomeSource;

  String? _workflowError;
  String? _selectionError;

  @override
  void initState() {
    super.initState();
    _loadRepos(initial: true);
  }

  @override
  void dispose() {
    _workflowController.dispose();
    _refController.dispose();
    _inputsController.dispose();
    super.dispose();
  }

  Future<void> _loadRepos({bool initial = false}) async {
    if (!initial) {
      setState(() {
        _reposLoading = true;
        _reposError = null;
      });
    }
    try {
      final payload = await ref.read(apiClientProvider).repos();
      if (!mounted) return;
      setState(() {
        _repos = payload.repos;
        _reposLoading = false;
        final selectable = _repos
            .where(_supportsDispatch)
            .map((repo) => repo.id)
            .toSet();
        _selected.retainAll(selectable);
      });
    } on ApiException catch (e) {
      if (!mounted) return;
      setState(() {
        _reposError = e.message;
        _reposLoading = false;
      });
    } catch (_) {
      if (!mounted) return;
      setState(() {
        _reposError = 'Could not load repositories.';
        _reposLoading = false;
      });
    }
  }

  void _revealOutcome() {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      final ctx = _outcomeKey.currentContext;
      if (!mounted || ctx == null) return;
      Scrollable.ensureVisible(
        ctx,
        duration: const Duration(milliseconds: 220),
        curve: Curves.easeOutCubic,
        alignmentPolicy: ScrollPositionAlignmentPolicy.keepVisibleAtEnd,
      );
    });
  }

  Future<void> _runRenovateAll() async {
    if (_busy != _Busy.none) return;
    FocusManager.instance.primaryFocus?.unfocus();
    setState(() {
      _busy = _Busy.quick;
      _error = null;
      _errorSource = null;
      _outcome = null;
      _outcomeSource = null;
    });
    try {
      final outcome = await ref.read(apiClientProvider).renovateAll();
      if (!mounted) return;
      setState(() {
        _outcome = outcome;
        _outcomeSource = _ActionSource.quick;
        _busy = _Busy.none;
      });
      _revealOutcome();
    } on ApiException catch (e) {
      if (!mounted) return;
      setState(() {
        _error = e.message;
        _errorSource = _ActionSource.quick;
        _busy = _Busy.none;
      });
    } catch (_) {
      if (!mounted) return;
      setState(() {
        _error = 'Could not run Renovate. Try again.';
        _errorSource = _ActionSource.quick;
        _busy = _Busy.none;
      });
    }
  }

  Future<void> _dispatch() async {
    if (_busy != _Busy.none) return;
    FocusManager.instance.primaryFocus?.unfocus();
    final workflow = _workflowController.text.trim();
    final gitRef = _refController.text.trim();
    final inputs = _inputsController.text.trim();
    final repoIds = _repos
        .where((repo) => _selected.contains(repo.id))
        .map((repo) => repo.id)
        .toList();

    final workflowError = workflow.isEmpty
        ? 'Enter a workflow file, for example renovate.yml.'
        : null;
    final selectionError = repoIds.isEmpty
        ? 'Select at least one repository.'
        : null;
    setState(() {
      _workflowError = workflowError;
      _selectionError = selectionError;
      _error = null;
      _errorSource = null;
    });
    if (workflowError != null || selectionError != null) return;

    setState(() {
      _busy = _Busy.dispatch;
      _outcome = null;
      _outcomeSource = null;
    });
    try {
      final outcome = await ref
          .read(apiClientProvider)
          .dispatchWorkflow(
            workflow: workflow,
            ref: gitRef,
            inputs: inputs,
            repoIds: repoIds,
          );
      if (!mounted) return;
      setState(() {
        _outcome = outcome;
        _outcomeSource = _ActionSource.dispatch;
        _busy = _Busy.none;
      });
      _revealOutcome();
    } on ApiException catch (e) {
      if (!mounted) return;
      setState(() {
        _error = e.message;
        _errorSource = _ActionSource.dispatch;
        _busy = _Busy.none;
      });
    } catch (_) {
      if (!mounted) return;
      setState(() {
        _error = 'Could not dispatch the workflow. Try again.';
        _errorSource = _ActionSource.dispatch;
        _busy = _Busy.none;
      });
    }
  }

  void _toggleRepo(int id, bool selected) {
    setState(() {
      if (selected) {
        _selected.add(id);
      } else {
        _selected.remove(id);
      }
      _selectionError = null;
    });
  }

  void _selectAll() {
    final selectable = _repos.where(_supportsDispatch).map((repo) => repo.id);
    setState(() {
      _selected
        ..clear()
        ..addAll(selectable);
      _selectionError = null;
    });
  }

  void _clearSelection() {
    setState(() {
      _selected.clear();
    });
  }

  @override
  Widget build(BuildContext context) {
    final idle = _busy == _Busy.none;
    final bottomInset = MediaQuery.viewInsetsOf(context).bottom;
    final maxHeight = MediaQuery.sizeOf(context).height * 0.92;

    return SafeArea(
      top: false,
      child: Padding(
        padding: EdgeInsets.only(bottom: bottomInset),
        child: ConstrainedBox(
          constraints: BoxConstraints(maxHeight: maxHeight),
          child: SingleChildScrollView(
            keyboardDismissBehavior: ScrollViewKeyboardDismissBehavior.onDrag,
            padding: const EdgeInsets.fromLTRB(20, 12, 20, 24),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                Center(
                  child: Container(
                    width: 38,
                    height: 4,
                    decoration: BoxDecoration(
                      color: gitLensBorder,
                      borderRadius: BorderRadius.circular(99),
                    ),
                  ),
                ),
                const SizedBox(height: 16),
                _header(),
                const SizedBox(height: 18),
                _quickCard(idle),
                if (_error != null && _errorSource == _ActionSource.quick) ...[
                  const SizedBox(height: 12),
                  _ErrorBanner(message: _error!),
                ],
                if (_outcome != null &&
                    _outcomeSource == _ActionSource.quick) ...[
                  const SizedBox(height: 12),
                  _OutcomeCard(key: _outcomeKey, outcome: _outcome!),
                ],
                const SizedBox(height: 22),
                _sectionHeading('Run another workflow'),
                const SizedBox(height: 12),
                _workflowField(idle),
                const SizedBox(height: 12),
                _refField(idle),
                const SizedBox(height: 12),
                _inputsField(idle),
                const SizedBox(height: 16),
                _reposHeader(idle),
                const SizedBox(height: 8),
                _reposBody(idle),
                if (_selectionError != null) ...[
                  const SizedBox(height: 8),
                  Text(
                    _selectionError!,
                    style: const TextStyle(
                      fontSize: 12,
                      color: _danger,
                      height: 1.35,
                    ),
                  ),
                ],
                const SizedBox(height: 18),
                _dispatchButton(idle),
                if (_error != null &&
                    _errorSource == _ActionSource.dispatch) ...[
                  const SizedBox(height: 12),
                  _ErrorBanner(message: _error!),
                ],
                if (_outcome != null &&
                    _outcomeSource == _ActionSource.dispatch) ...[
                  const SizedBox(height: 12),
                  _OutcomeCard(key: _outcomeKey, outcome: _outcome!),
                ],
              ],
            ),
          ),
        ),
      ),
    );
  }

  Widget _header() {
    return Row(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Container(
          padding: const EdgeInsets.all(9),
          decoration: BoxDecoration(
            color: gitLensGreen.withValues(alpha: 0.12),
            borderRadius: BorderRadius.circular(12),
            border: Border.all(color: gitLensGreen.withValues(alpha: 0.3)),
          ),
          child: const Icon(
            Icons.play_arrow_rounded,
            size: 20,
            color: gitLensGreen,
          ),
        ),
        const SizedBox(width: 12),
        const Expanded(
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Text(
                'Run workflow',
                style: TextStyle(fontSize: 18, fontWeight: FontWeight.w800),
              ),
              SizedBox(height: 2),
              Text(
                'Dispatch GitHub Actions across your repositories.',
                style: TextStyle(
                  fontSize: 12,
                  color: gitLensMuted,
                  height: 1.35,
                ),
              ),
            ],
          ),
        ),
        IconButton(
          tooltip: 'Close',
          onPressed: () => Navigator.of(context).pop(),
          icon: const Icon(Icons.close_rounded, size: 20),
          color: gitLensMuted,
          visualDensity: VisualDensity.compact,
        ),
      ],
    );
  }

  Widget _quickCard(bool idle) {
    final running = _busy == _Busy.quick;
    return Container(
      padding: const EdgeInsets.all(14),
      decoration: BoxDecoration(
        gradient: const LinearGradient(
          begin: Alignment.topLeft,
          end: Alignment.bottomRight,
          colors: [gitLensSurfaceRaised, gitLensSurface],
        ),
        borderRadius: BorderRadius.circular(16),
        border: Border.all(color: gitLensBorder),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          const Row(
            children: [
              Icon(Icons.auto_fix_high_outlined, size: 16, color: gitLensGreen),
              SizedBox(width: 7),
              Expanded(
                child: Text(
                  'QUICK ACTION',
                  style: TextStyle(
                    fontSize: 10.5,
                    fontWeight: FontWeight.w700,
                    letterSpacing: 0.8,
                    color: gitLensMuted,
                  ),
                ),
              ),
            ],
          ),
          const SizedBox(height: 8),
          const Text(
            'Keep dependencies fresh everywhere',
            style: TextStyle(fontSize: 14, fontWeight: FontWeight.w700),
          ),
          const SizedBox(height: 4),
          const Text(
            'Dispatches renovate.yml to every GitHub repository on its default branch. Forgejo repositories are skipped.',
            style: TextStyle(fontSize: 12, color: gitLensMuted, height: 1.4),
          ),
          const SizedBox(height: 12),
          SizedBox(
            width: double.infinity,
            child: FilledButton(
              key: const Key('renovate-all-button'),
              onPressed: idle ? _runRenovateAll : null,
              style: FilledButton.styleFrom(
                padding: const EdgeInsets.symmetric(
                  horizontal: 14,
                  vertical: 12,
                ),
                minimumSize: const Size.fromHeight(44),
              ),
              child: Row(
                mainAxisAlignment: MainAxisAlignment.center,
                mainAxisSize: MainAxisSize.min,
                children: [
                  if (running)
                    const SizedBox(
                      width: 16,
                      height: 16,
                      child: CircularProgressIndicator(strokeWidth: 2),
                    )
                  else
                    const Icon(Icons.play_arrow_rounded, size: 18),
                  const SizedBox(width: 8),
                  Flexible(
                    child: Text(
                      running
                          ? 'Running Renovate…'
                          : 'Run Renovate on all repositories',
                      textAlign: TextAlign.center,
                    ),
                  ),
                ],
              ),
            ),
          ),
        ],
      ),
    );
  }

  Widget _sectionHeading(String text) {
    return Row(
      children: [
        Flexible(
          child: Text(
            text,
            style: const TextStyle(fontSize: 15, fontWeight: FontWeight.w800),
          ),
        ),
        const SizedBox(width: 12),
        const Expanded(child: Divider(height: 1)),
      ],
    );
  }

  Widget _workflowField(bool idle) {
    return TextField(
      key: const Key('workflow-file-field'),
      controller: _workflowController,
      enabled: idle,
      autocorrect: false,
      enableSuggestions: false,
      textInputAction: TextInputAction.next,
      onChanged: (_) {
        if (_workflowError != null) {
          setState(() => _workflowError = null);
        }
      },
      decoration: InputDecoration(
        labelText: 'Workflow file',
        hintText: 'renovate.yml',
        helperText: 'File under .github/workflows or a numeric workflow ID.',
        helperMaxLines: 2,
        prefixIcon: const Icon(Icons.account_tree_outlined, size: 19),
        errorText: _workflowError,
      ),
    );
  }

  Widget _refField(bool idle) {
    return TextField(
      key: const Key('workflow-ref-field'),
      controller: _refController,
      enabled: idle,
      autocorrect: false,
      enableSuggestions: false,
      textInputAction: TextInputAction.next,
      decoration: const InputDecoration(
        labelText: 'Git ref (optional)',
        hintText: 'Defaults to each repository’s branch',
        prefixIcon: Icon(Icons.call_split_rounded, size: 19),
      ),
    );
  }

  Widget _inputsField(bool idle) {
    return TextField(
      key: const Key('workflow-inputs-field'),
      controller: _inputsController,
      enabled: idle,
      keyboardType: TextInputType.multiline,
      minLines: 2,
      maxLines: 4,
      style: const TextStyle(fontFamily: 'monospace', fontSize: 12.5),
      decoration: const InputDecoration(
        labelText: 'Inputs JSON (optional)',
        hintText: '{"dry_run": true}',
        alignLabelWithHint: true,
      ),
    );
  }

  Widget _reposHeader(bool idle) {
    final selectableCount = _repos.where(_supportsDispatch).length;
    final canSelectAll =
        idle &&
        !_reposLoading &&
        selectableCount > 0 &&
        _selected.length < selectableCount;
    final canClear = idle && _selected.isNotEmpty;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        Row(
          children: [
            const Expanded(
              child: Text(
                'Repositories',
                style: TextStyle(fontSize: 13.5, fontWeight: FontWeight.w700),
              ),
            ),
            Text(
              '${_selected.length} selected',
              style: const TextStyle(
                fontSize: 11.5,
                color: gitLensMuted,
                fontWeight: FontWeight.w600,
              ),
            ),
          ],
        ),
        Wrap(
          spacing: 4,
          children: [
            TextButton.icon(
              key: const Key('select-all-repos-button'),
              onPressed: canSelectAll ? _selectAll : null,
              style: TextButton.styleFrom(
                visualDensity: VisualDensity.compact,
                padding: const EdgeInsets.symmetric(horizontal: 8),
                minimumSize: const Size(0, 34),
              ),
              icon: const Icon(Icons.done_all_rounded, size: 16),
              label: const Text('Select all'),
            ),
            TextButton(
              key: const Key('clear-repos-button'),
              onPressed: canClear ? _clearSelection : null,
              style: TextButton.styleFrom(
                visualDensity: VisualDensity.compact,
                padding: const EdgeInsets.symmetric(horizontal: 8),
                minimumSize: const Size(0, 34),
              ),
              child: const Text('Clear'),
            ),
          ],
        ),
      ],
    );
  }

  Widget _reposBody(bool idle) {
    if (_reposLoading) {
      return Column(
        children: [
          for (var i = 0; i < 3; i++)
            Padding(
              padding: const EdgeInsets.only(bottom: 8),
              child: Container(
                height: 54,
                decoration: BoxDecoration(
                  color: gitLensBackground,
                  borderRadius: BorderRadius.circular(12),
                  border: Border.all(color: gitLensBorder),
                ),
              ),
            ),
        ],
      );
    }
    final error = _reposError;
    if (error != null) {
      return ErrorPane(message: error, onRetry: _loadRepos);
    }
    if (_repos.isEmpty) {
      return Container(
        padding: const EdgeInsets.all(14),
        decoration: BoxDecoration(
          color: gitLensBackground,
          borderRadius: BorderRadius.circular(14),
          border: Border.all(color: gitLensBorder),
        ),
        child: const Text(
          'No tracked repositories yet. Import repositories first.',
          style: TextStyle(fontSize: 12.5, color: gitLensMuted, height: 1.4),
        ),
      );
    }
    return Material(
      color: gitLensBackground,
      clipBehavior: Clip.antiAlias,
      shape: RoundedRectangleBorder(
        borderRadius: BorderRadius.circular(14),
        side: const BorderSide(color: gitLensBorder),
      ),
      child: Column(
        children: [
          for (var i = 0; i < _repos.length; i++) ...[
            if (i > 0) const Divider(height: 1),
            _repoTile(_repos[i], idle),
          ],
        ],
      ),
    );
  }

  Widget _repoTile(Repository repo, bool idle) {
    final supported = _supportsDispatch(repo);
    final checked = _selected.contains(repo.id);
    return CheckboxListTile(
      key: ValueKey('repo-${repo.id}'),
      value: checked,
      onChanged: supported && idle
          ? (value) => _toggleRepo(repo.id, value ?? false)
          : null,
      controlAffinity: ListTileControlAffinity.leading,
      dense: true,
      visualDensity: VisualDensity.compact,
      contentPadding: const EdgeInsets.symmetric(horizontal: 6),
      title: Row(
        children: [
          Expanded(
            child: Text(
              repo.fullName,
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
              style: TextStyle(
                fontSize: 13,
                fontWeight: FontWeight.w600,
                color: supported ? _ink : gitLensMuted,
              ),
            ),
          ),
          if (!supported) ...[
            const SizedBox(width: 8),
            const StatusPill(label: 'unsupported', color: gitLensMuted),
          ],
        ],
      ),
      subtitle: Text(
        _providerLabel(repo.provider),
        style: const TextStyle(fontSize: 11, color: gitLensMuted),
      ),
    );
  }

  Widget _dispatchButton(bool idle) {
    final running = _busy == _Busy.dispatch;
    final enabled = idle && !_reposLoading && _reposError == null;
    return SizedBox(
      width: double.infinity,
      child: FilledButton.icon(
        key: const Key('dispatch-workflow-button'),
        onPressed: enabled ? _dispatch : null,
        style: FilledButton.styleFrom(minimumSize: const Size.fromHeight(44)),
        icon: running
            ? const SizedBox(
                width: 16,
                height: 16,
                child: CircularProgressIndicator(strokeWidth: 2),
              )
            : const Icon(Icons.send_rounded, size: 17),
        label: Text(running ? 'Dispatching…' : 'Dispatch workflow'),
      ),
    );
  }
}

class _ErrorBanner extends StatelessWidget {
  const _ErrorBanner({required this.message});

  final String message;

  @override
  Widget build(BuildContext context) {
    return Container(
      padding: const EdgeInsets.all(12),
      decoration: BoxDecoration(
        color: _danger.withValues(alpha: 0.1),
        borderRadius: BorderRadius.circular(12),
        border: Border.all(color: _danger.withValues(alpha: 0.4)),
      ),
      child: Row(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          const Icon(Icons.error_outline, size: 17, color: _danger),
          const SizedBox(width: 8),
          Expanded(
            child: Text(
              message,
              style: const TextStyle(fontSize: 12, color: _danger, height: 1.4),
            ),
          ),
        ],
      ),
    );
  }
}

class _OutcomeCard extends StatelessWidget {
  const _OutcomeCard({super.key, required this.outcome});

  final WorkflowDispatchOutcome outcome;

  @override
  Widget build(BuildContext context) {
    final hasError = outcome.error.isNotEmpty;
    final hasIssues = hasError || outcome.failed > 0;
    final allSkipped =
        !hasIssues &&
        outcome.succeeded == 0 &&
        outcome.skipped > 0 &&
        outcome.total > 0;
    final tone = hasIssues
        ? _danger
        : allSkipped
        ? gitLensMuted
        : gitLensGreen;
    final pillLabel = hasError
        ? 'Failed'
        : outcome.failed > 0
        ? '${outcome.failed} failed'
        : 'Done';

    return Container(
      padding: const EdgeInsets.all(14),
      decoration: BoxDecoration(
        color: gitLensBackground,
        borderRadius: BorderRadius.circular(16),
        border: Border.all(color: tone.withValues(alpha: 0.45)),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          Row(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Container(
                padding: const EdgeInsets.all(6),
                decoration: BoxDecoration(
                  color: tone.withValues(alpha: 0.12),
                  borderRadius: BorderRadius.circular(8),
                ),
                child: Icon(
                  hasIssues
                      ? Icons.error_outline
                      : allSkipped
                      ? Icons.skip_next_rounded
                      : Icons.check_rounded,
                  size: 15,
                  color: tone,
                ),
              ),
              const SizedBox(width: 10),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Row(
                      children: [
                        const Expanded(
                          child: Text(
                            'Dispatch result',
                            style: TextStyle(
                              fontSize: 13.5,
                              fontWeight: FontWeight.w700,
                            ),
                          ),
                        ),
                        const SizedBox(width: 8),
                        StatusPill(label: pillLabel, color: tone),
                      ],
                    ),
                    const SizedBox(height: 5),
                    Text(
                      outcome.summary,
                      style: TextStyle(
                        fontSize: 12.5,
                        color: hasError ? _danger : gitLensMuted,
                        height: 1.4,
                      ),
                    ),
                  ],
                ),
              ),
            ],
          ),
          for (final result in outcome.results) ...[
            const SizedBox(height: 10),
            _ResultRow(result: result),
          ],
        ],
      ),
    );
  }
}

class _ResultRow extends StatelessWidget {
  const _ResultRow({required this.result});

  final WorkflowDispatchResult result;

  @override
  Widget build(BuildContext context) {
    final status = _workflowStatusLabel(result.status);
    final tone = _workflowStatusColor(status);
    return Container(
      padding: const EdgeInsets.all(10),
      decoration: BoxDecoration(
        color: gitLensSurface,
        borderRadius: BorderRadius.circular(12),
        border: Border.all(color: gitLensBorder),
      ),
      child: Row(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  result.fullName.isEmpty
                      ? 'Unknown repository'
                      : result.fullName,
                  style: const TextStyle(
                    fontSize: 12.5,
                    fontWeight: FontWeight.w700,
                    height: 1.3,
                  ),
                ),
                if (result.ref.isNotEmpty) ...[
                  const SizedBox(height: 4),
                  Row(
                    children: [
                      const Icon(
                        Icons.call_split_rounded,
                        size: 11,
                        color: gitLensMuted,
                      ),
                      const SizedBox(width: 4),
                      Expanded(
                        child: Text(
                          result.ref,
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: const TextStyle(
                            fontSize: 11,
                            color: gitLensMuted,
                            fontFamily: 'monospace',
                          ),
                        ),
                      ),
                    ],
                  ),
                ],
                if (result.message.isNotEmpty) ...[
                  const SizedBox(height: 5),
                  Text(
                    result.message,
                    style: const TextStyle(
                      fontSize: 11.5,
                      color: gitLensMuted,
                      height: 1.35,
                    ),
                  ),
                ],
              ],
            ),
          ),
          const SizedBox(width: 8),
          StatusPill(label: status, color: tone),
        ],
      ),
    );
  }
}
