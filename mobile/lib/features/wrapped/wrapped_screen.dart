import 'dart:async';
import 'dart:math' as math;

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:intl/intl.dart' hide TextDirection;

import '../../core/auth.dart';
import '../../core/models.dart';
import '../../ui/theme.dart';

const _ink = Color(0xFFE6EDF3);
const _greenBright = Color(0xFF7EE787);
const _purple = Color(0xFFD2A8FF);
const _amber = Color(0xFFD29922);

const _minSelectableYear = 2020;
const _slideCount = 8;

final _decimal = NumberFormat.decimalPattern('en_US');
final _shortDate = DateFormat('MMM d');

const _monthLetters = ['J', 'F', 'M', 'A', 'M', 'J', 'J', 'A', 'S', 'O', 'N', 'D'];
const _monthNames = [
  'January',
  'February',
  'March',
  'April',
  'May',
  'June',
  'July',
  'August',
  'September',
  'October',
  'November',
  'December',
];
const _weekdayNames = ['Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday', 'Sunday'];
const _weekdayLetters = ['M', 'T', 'W', 'T', 'F', 'S', 'S'];

/// Green ramp for the heatmap, from no commits to a lot of commits.
const _heatColors = [
  Color(0xFF161B22),
  Color(0xFF0E4429),
  Color(0xFF006D32),
  Color(0xFF26A641),
  Color(0xFF39D353),
];

const _slideAccents = <(Color, Color)>[
  (gitLensGreen, gitLensBlue),
  (gitLensGreen, _greenBright),
  (gitLensBlue, _purple),
  (_amber, gitLensGreen),
  (gitLensBlue, gitLensGreen),
  (_purple, gitLensBlue),
  (gitLensGreen, Color(0xFF56D364)),
  (gitLensGreen, gitLensBlue),
];

const _headlineStyle = TextStyle(
  fontSize: 27,
  fontWeight: FontWeight.w900,
  height: 1.14,
  letterSpacing: -0.8,
  color: _ink,
);

const _cardDecoration = BoxDecoration(
  color: Color(0xE6161B22),
  borderRadius: BorderRadius.all(Radius.circular(20)),
  border: Border.fromBorderSide(BorderSide(color: gitLensBorder)),
);

String _formatCount(int value) => _decimal.format(value);

String _friendlyDate(String raw) {
  final parsed = DateTime.tryParse(raw);
  if (parsed == null) return raw.isEmpty ? 'A standout day' : raw;
  return _shortDate.format(parsed);
}

String _capitalize(String value) {
  if (value.isEmpty) return value;
  return value[0].toUpperCase() + value.substring(1);
}

int _daysInYear(int year) => DateTime.utc(year + 1, 1, 1).difference(DateTime.utc(year, 1, 1)).inDays;

int _weekdayIndexOf(String name) {
  final target = name.trim().toLowerCase();
  if (target.isEmpty) return -1;
  return _weekdayNames.indexWhere((day) => day.toLowerCase() == target);
}

/// One-sentence summary of the year, shown on the finale and copied to the
/// clipboard by the share button.
String _recapText(YearStats stats, int year) {
  final buffer = StringBuffer('GitLens Wrapped $year — ');
  buffer.write(
    '${_formatCount(stats.totalCommits)} commit${stats.totalCommits == 1 ? '' : 's'} '
    'across ${stats.activeDays} active day${stats.activeDays == 1 ? '' : 's'}',
  );
  if (stats.longestStreak > 0) {
    buffer.write(', with a ${stats.longestStreak}-day longest streak');
  }
  if (stats.topRepos.isNotEmpty) {
    final top = stats.topRepos.first;
    final name = top.fullName.isEmpty ? 'my top repo' : top.fullName;
    buffer.write(', led by $name (${_formatCount(top.commits)} commits)');
  }
  final peak = stats.mostActiveDay;
  if (peak != null && peak.count > 0) {
    buffer.write('. Peak day: ${_friendlyDate(peak.date)} with ${_formatCount(peak.count)} commits');
  } else {
    buffer.write('.');
  }
  return buffer.toString();
}

class WrappedScreen extends ConsumerStatefulWidget {
  const WrappedScreen({super.key, this.year});

  /// Year to show; defaults to the current year.
  final int? year;

  @override
  ConsumerState<WrappedScreen> createState() => _WrappedScreenState();
}

class _WrappedScreenState extends ConsumerState<WrappedScreen> {
  late int _year;
  late int _minYear;
  late int _maxYear;
  late Future<YearStats?> _future;
  final _pageController = PageController(keepPage: false);
  int _page = 0;

  @override
  void initState() {
    super.initState();
    final now = DateTime.now().year;
    _year = widget.year ?? now;
    _minYear = math.min(_minSelectableYear, _year);
    _maxYear = math.max(now, _year);
    _future = _load();
  }

  Future<YearStats?> _load() => ref.read(apiClientProvider).yearStats(year: _year);

  void _reload() {
    setState(() {
      _future = _load();
    });
  }

  void _selectYear(int year) {
    if (year == _year || year < _minYear || year > _maxYear) return;
    _page = 0;
    if (_pageController.hasClients) {
      _pageController.jumpToPage(0);
    }
    setState(() {
      _year = year;
      _future = _load();
    });
  }

  void _goTo(int index) {
    if (index < 0 || index >= _slideCount) return;
    unawaited(
      _pageController.animateToPage(
        index,
        duration: const Duration(milliseconds: 420),
        curve: Curves.easeOutCubic,
      ),
    );
  }

  void _onPageChanged(int index) {
    if (index == _page) return;
    setState(() => _page = index);
  }

  Future<void> _shareRecap(String text) async {
    final messenger = ScaffoldMessenger.of(context);
    var copied = true;
    try {
      await Clipboard.setData(ClipboardData(text: text));
    } catch (_) {
      copied = false;
    }
    if (!mounted) return;
    messenger.hideCurrentSnackBar();
    messenger.showSnackBar(
      SnackBar(
        behavior: SnackBarBehavior.floating,
        backgroundColor: gitLensSurfaceRaised,
        duration: const Duration(seconds: 2),
        shape: RoundedRectangleBorder(
          borderRadius: BorderRadius.circular(14),
          side: const BorderSide(color: gitLensBorder),
        ),
        content: Row(
          children: [
            Icon(
              copied ? Icons.check_circle_rounded : Icons.error_outline_rounded,
              size: 18,
              color: copied ? gitLensGreen : _amber,
            ),
            const SizedBox(width: 10),
            Expanded(
              child: Text(
                copied ? 'Recap copied to clipboard' : 'Could not copy the recap',
                style: const TextStyle(fontSize: 13, fontWeight: FontWeight.w600, color: _ink),
              ),
            ),
          ],
        ),
      ),
    );
  }

  void _close() {
    Navigator.of(context).pop();
  }

  @override
  void dispose() {
    _pageController.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final accent = _slideAccents[_page < 0
        ? 0
        : (_page >= _slideAccents.length ? _slideAccents.length - 1 : _page)];
    return Scaffold(
      backgroundColor: gitLensBackground,
      body: Stack(
        fit: StackFit.expand,
        children: [
          _WrappedBackdrop(accent: accent),
          SafeArea(
            child: Column(
              children: [
                _TopBar(
                  year: _year,
                  minYear: _minYear,
                  maxYear: _maxYear,
                  onBack: _close,
                  onYearChanged: _selectYear,
                ),
                Expanded(
                  child: FutureBuilder<YearStats?>(
                    future: _future,
                    builder: (context, snapshot) {
                      if (snapshot.connectionState == ConnectionState.waiting) {
                        return _WrappedLoading(year: _year);
                      }
                      if (snapshot.hasError) {
                        return _WrappedError(error: snapshot.error, onRetry: _reload);
                      }
                      final stats = snapshot.data;
                      if (stats == null || stats.totalCommits <= 0) {
                        return _WrappedEmpty(year: _year, onBack: _close);
                      }
                      final dataYear = stats.year > 0 ? stats.year : _year;
                      final recap = _recapText(stats, dataYear);
                      return Column(
                        children: [
                          _ProgressBar(page: _page, count: _slideCount),
                          if (stats.backfill?.isActive == true) _BackfillNotice(backfill: stats.backfill!),
                          Expanded(
                            child: PageView.builder(
                              controller: _pageController,
                              itemCount: _slideCount,
                              onPageChanged: _onPageChanged,
                              itemBuilder: (context, index) {
                                switch (index) {
                                  case 0:
                                    return _CoverSlide(stats: stats, year: dataYear);
                                  case 1:
                                    return _TotalSlide(stats: stats, year: dataYear);
                                  case 2:
                                    return _ConsistencySlide(stats: stats, year: dataYear);
                                  case 3:
                                    return _PeakSlide(stats: stats);
                                  case 4:
                                    return _MonthlySlide(stats: stats);
                                  case 5:
                                    return _TopReposSlide(stats: stats, year: dataYear);
                                  case 6:
                                    return _HeatmapSlide(stats: stats, year: dataYear);
                                  default:
                                    return _FinaleSlide(
                                      year: dataYear,
                                      recap: recap,
                                      onShare: () => unawaited(_shareRecap(recap)),
                                      onBack: _close,
                                    );
                                }
                              },
                            ),
                          ),
                          _StoryFooter(
                            page: _page,
                            count: _slideCount,
                            onPrevious: _page > 0 ? () => _goTo(_page - 1) : null,
                            onNext: _page < _slideCount - 1 ? () => _goTo(_page + 1) : null,
                          ),
                        ],
                      );
                    },
                  ),
                ),
              ],
            ),
          ),
        ],
      ),
    );
  }
}

// ---------------------------------------------------------------------------
// Backdrop and top chrome
// ---------------------------------------------------------------------------

class _WrappedBackdrop extends StatelessWidget {
  const _WrappedBackdrop({required this.accent});

  final (Color, Color) accent;

  @override
  Widget build(BuildContext context) {
    return DecoratedBox(
      decoration: const BoxDecoration(
        gradient: LinearGradient(
          begin: Alignment.topCenter,
          end: Alignment.bottomCenter,
          colors: [Color(0xFF0D1117), Color(0xFF0B1218), Color(0xFF0D1117)],
        ),
      ),
      child: Stack(
        fit: StackFit.expand,
        children: [
          AnimatedContainer(
            duration: const Duration(milliseconds: 600),
            curve: Curves.easeOut,
            decoration: BoxDecoration(
              gradient: RadialGradient(
                center: const Alignment(-0.85, -0.8),
                radius: 0.95,
                colors: [accent.$1.withValues(alpha: 0.22), Colors.transparent],
              ),
            ),
          ),
          AnimatedContainer(
            duration: const Duration(milliseconds: 600),
            curve: Curves.easeOut,
            decoration: BoxDecoration(
              gradient: RadialGradient(
                center: const Alignment(0.9, 0.85),
                radius: 1.0,
                colors: [accent.$2.withValues(alpha: 0.18), Colors.transparent],
              ),
            ),
          ),
          const IgnorePointer(
            child: RepaintBoundary(
              child: CustomPaint(painter: _DotGridPainter()),
            ),
          ),
        ],
      ),
    );
  }
}

class _DotGridPainter extends CustomPainter {
  const _DotGridPainter();

  @override
  void paint(Canvas canvas, Size size) {
    final paint = Paint()..color = _ink.withValues(alpha: 0.035);
    const spacing = 26.0;
    for (var x = 13.0; x < size.width; x += spacing) {
      for (var y = 13.0; y < size.height; y += spacing) {
        canvas.drawCircle(Offset(x, y), 0.9, paint);
      }
    }
  }

  @override
  bool shouldRepaint(covariant _DotGridPainter oldDelegate) => false;
}

class _TopBar extends StatelessWidget {
  const _TopBar({
    required this.year,
    required this.minYear,
    required this.maxYear,
    required this.onBack,
    required this.onYearChanged,
  });

  final int year;
  final int minYear;
  final int maxYear;
  final VoidCallback onBack;
  final ValueChanged<int> onYearChanged;

  @override
  Widget build(BuildContext context) {
    return Padding(
      padding: const EdgeInsets.fromLTRB(6, 2, 12, 2),
      child: SizedBox(
        height: 46,
        child: Row(
          children: [
            IconButton(
              onPressed: onBack,
              tooltip: 'Back to Metrics',
              color: _ink,
              icon: const Icon(Icons.arrow_back_rounded, size: 21),
              padding: EdgeInsets.zero,
              constraints: const BoxConstraints.tightFor(width: 42, height: 42),
            ),
            const SizedBox(width: 2),
            const Icon(Icons.auto_awesome, size: 13, color: gitLensGreen),
            const SizedBox(width: 6),
            const Expanded(
              child: Text(
                'Wrapped',
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(fontSize: 15, fontWeight: FontWeight.w800, letterSpacing: -0.1, color: _ink),
              ),
            ),
            _YearSwitcher(year: year, minYear: minYear, maxYear: maxYear, onChanged: onYearChanged),
          ],
        ),
      ),
    );
  }
}

class _YearSwitcher extends StatelessWidget {
  const _YearSwitcher({required this.year, required this.minYear, required this.maxYear, required this.onChanged});

  final int year;
  final int minYear;
  final int maxYear;
  final ValueChanged<int> onChanged;

  @override
  Widget build(BuildContext context) {
    final years = [for (var y = maxYear; y >= minYear; y--) y];
    final canGoOlder = year > minYear;
    final canGoNewer = year < maxYear;
    return Material(
      color: gitLensSurface.withValues(alpha: 0.82),
      shape: StadiumBorder(side: BorderSide(color: gitLensBorder)),
      clipBehavior: Clip.antiAlias,
      child: SizedBox(
        height: 40,
        child: Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            _YearChevron(
              icon: Icons.chevron_left_rounded,
              tooltip: 'Show previous year',
              onTap: canGoOlder ? () => onChanged(year - 1) : null,
            ),
            PopupMenuButton<int>(
              tooltip: 'Select year',
              initialValue: year,
              onSelected: onChanged,
              padding: EdgeInsets.zero,
              position: PopupMenuPosition.under,
              color: gitLensSurfaceRaised,
              shape: RoundedRectangleBorder(
                borderRadius: BorderRadius.circular(12),
                side: const BorderSide(color: gitLensBorder),
              ),
              itemBuilder: (context) => [
                for (final y in years)
                  PopupMenuItem<int>(
                    value: y,
                    height: 40,
                    child: Row(
                      children: [
                        if (y == year)
                          const Icon(Icons.check_rounded, size: 15, color: gitLensGreen)
                        else
                          const SizedBox(width: 15),
                        const SizedBox(width: 8),
                        Text(
                          '$y',
                          style: TextStyle(
                            fontSize: 13,
                            fontWeight: y == year ? FontWeight.w800 : FontWeight.w500,
                            color: y == year ? gitLensGreen : _ink,
                          ),
                        ),
                      ],
                    ),
                  ),
              ],
              child: Padding(
                padding: const EdgeInsets.symmetric(horizontal: 3, vertical: 8),
                child: Text(
                  '$year',
                  style: const TextStyle(fontSize: 13.5, fontWeight: FontWeight.w800, letterSpacing: 0.3, color: _ink),
                ),
              ),
            ),
            _YearChevron(
              icon: Icons.chevron_right_rounded,
              tooltip: 'Show next year',
              onTap: canGoNewer ? () => onChanged(year + 1) : null,
            ),
          ],
        ),
      ),
    );
  }
}

class _YearChevron extends StatelessWidget {
  const _YearChevron({required this.icon, required this.tooltip, this.onTap});

  final IconData icon;
  final String tooltip;
  final VoidCallback? onTap;

  @override
  Widget build(BuildContext context) {
    final enabled = onTap != null;
    return Tooltip(
      message: tooltip,
      excludeFromSemantics: true,
      child: Semantics(
        button: true,
        enabled: enabled,
        label: tooltip,
        child: InkWell(
          customBorder: const StadiumBorder(),
          onTap: onTap,
          child: SizedBox(
            width: 34,
            height: 38,
            child: Icon(
              icon,
              size: 20,
              color: enabled ? _ink : gitLensMuted.withValues(alpha: 0.3),
            ),
          ),
        ),
      ),
    );
  }
}

class _ProgressBar extends StatelessWidget {
  const _ProgressBar({required this.page, required this.count});

  final int page;
  final int count;

  @override
  Widget build(BuildContext context) {
    return Semantics(
      label: 'Slide ${page + 1} of $count',
      child: Padding(
        padding: const EdgeInsets.fromLTRB(18, 6, 18, 4),
        child: Row(
          children: [
            for (var i = 0; i < count; i++) ...[
              if (i > 0) const SizedBox(width: 4),
              Expanded(
                child: AnimatedContainer(
                  duration: const Duration(milliseconds: 280),
                  curve: Curves.easeOut,
                  height: 3,
                  decoration: BoxDecoration(
                    color: i < page
                        ? gitLensGreen.withValues(alpha: 0.75)
                        : i == page
                            ? _greenBright
                            : _ink.withValues(alpha: 0.14),
                    borderRadius: BorderRadius.circular(999),
                    boxShadow: i == page
                        ? [BoxShadow(color: gitLensGreen.withValues(alpha: 0.55), blurRadius: 6)]
                        : null,
                  ),
                ),
              ),
            ],
          ],
        ),
      ),
    );
  }
}

class _BackfillNotice extends StatelessWidget {
  const _BackfillNotice({required this.backfill});

  final YearBackfill backfill;

  @override
  Widget build(BuildContext context) {
    final remaining = backfill.pending + backfill.running;
    final total = remaining + backfill.done + backfill.error;
    final label = backfill.status == 'error'
        ? 'Some repository history could not be filled in yet — totals may still grow.'
        : 'Backfilling commit history${total > 0 ? ' · $remaining of $total repos left' : ''} — totals may still grow.';
    return Padding(
      padding: const EdgeInsets.fromLTRB(20, 4, 20, 0),
      child: Row(
        children: [
          const Icon(Icons.sync_rounded, size: 12, color: _amber),
          const SizedBox(width: 6),
          Expanded(
            child: Text(
              label,
              maxLines: 2,
              overflow: TextOverflow.ellipsis,
              style: const TextStyle(fontSize: 10.5, color: gitLensMuted, height: 1.25),
            ),
          ),
        ],
      ),
    );
  }
}

// ---------------------------------------------------------------------------
// Loading, error and empty states
// ---------------------------------------------------------------------------

class _WrappedLoading extends StatelessWidget {
  const _WrappedLoading({required this.year});

  final int year;

  @override
  Widget build(BuildContext context) {
    return Center(
      child: Padding(
        padding: const EdgeInsets.all(32),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            const SizedBox(
              width: 30,
              height: 30,
              child: CircularProgressIndicator(strokeWidth: 2.4),
            ),
            const SizedBox(height: 20),
            Text('Wrapping up $year…', style: const TextStyle(fontSize: 17, fontWeight: FontWeight.w800, color: _ink)),
            const SizedBox(height: 6),
            const Text(
              'Counting commits, streaks and late-night pushes.',
              textAlign: TextAlign.center,
              style: TextStyle(fontSize: 12.5, color: gitLensMuted, height: 1.4),
            ),
          ],
        ),
      ),
    );
  }
}

class _WrappedError extends StatelessWidget {
  const _WrappedError({required this.error, required this.onRetry});

  final Object? error;
  final VoidCallback onRetry;

  @override
  Widget build(BuildContext context) {
    final message = error?.toString() ?? 'Something went wrong while building your Wrapped.';
    return Center(
      child: SingleChildScrollView(
        padding: const EdgeInsets.all(32),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            Container(
              width: 64,
              height: 64,
              decoration: BoxDecoration(
                shape: BoxShape.circle,
                color: gitLensSurface,
                border: Border.all(color: gitLensBorder),
              ),
              child: const Icon(Icons.cloud_off_rounded, size: 28, color: gitLensMuted),
            ),
            const SizedBox(height: 16),
            const Text(
              "Couldn't load Wrapped",
              textAlign: TextAlign.center,
              style: TextStyle(fontSize: 19, fontWeight: FontWeight.w800, color: _ink),
            ),
            const SizedBox(height: 8),
            Text(
              message,
              textAlign: TextAlign.center,
              style: const TextStyle(fontSize: 12.5, color: gitLensMuted, height: 1.45),
            ),
            const SizedBox(height: 20),
            FilledButton.icon(
              onPressed: onRetry,
              icon: const Icon(Icons.refresh_rounded, size: 18),
              label: const Text('Retry'),
              style: FilledButton.styleFrom(
                backgroundColor: gitLensGreen,
                foregroundColor: gitLensBackground,
                minimumSize: const Size(0, 46),
                padding: const EdgeInsets.symmetric(horizontal: 22),
                shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(14)),
                textStyle: const TextStyle(fontSize: 13.5, fontWeight: FontWeight.w800),
              ),
            ),
          ],
        ),
      ),
    );
  }
}

class _WrappedEmpty extends StatelessWidget {
  const _WrappedEmpty({required this.year, required this.onBack});

  final int year;
  final VoidCallback onBack;

  @override
  Widget build(BuildContext context) {
    return Center(
      child: SingleChildScrollView(
        padding: const EdgeInsets.all(32),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            Container(
              width: 72,
              height: 72,
              decoration: BoxDecoration(
                shape: BoxShape.circle,
                gradient: LinearGradient(
                  begin: Alignment.topLeft,
                  end: Alignment.bottomRight,
                  colors: [gitLensGreen.withValues(alpha: 0.18), gitLensBlue.withValues(alpha: 0.14)],
                ),
                border: Border.all(color: gitLensGreen.withValues(alpha: 0.35)),
              ),
              child: const Icon(Icons.auto_awesome_outlined, size: 30, color: gitLensGreen),
            ),
            const SizedBox(height: 18),
            Text(
              'No wrapped yet for $year',
              textAlign: TextAlign.center,
              style: const TextStyle(fontSize: 21, fontWeight: FontWeight.w900, letterSpacing: -0.3, color: _ink),
            ),
            const SizedBox(height: 8),
            Text(
              'No commits were recorded in $year. Pick another year above or head back to Metrics to keep exploring.',
              textAlign: TextAlign.center,
              style: const TextStyle(fontSize: 13, color: gitLensMuted, height: 1.45),
            ),
            const SizedBox(height: 22),
            OutlinedButton(
              onPressed: onBack,
              style: OutlinedButton.styleFrom(
                foregroundColor: _ink,
                side: const BorderSide(color: gitLensBorder),
                minimumSize: const Size(0, 46),
                padding: const EdgeInsets.symmetric(horizontal: 16),
                shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(14)),
                textStyle: const TextStyle(fontSize: 13.5, fontWeight: FontWeight.w700),
              ),
              child: const _ButtonContent(icon: Icons.insights_outlined, label: 'Back to Metrics'),
            ),
          ],
        ),
      ),
    );
  }
}

// ---------------------------------------------------------------------------
// Footer controls
// ---------------------------------------------------------------------------

class _StoryFooter extends StatelessWidget {
  const _StoryFooter({required this.page, required this.count, this.onPrevious, this.onNext});

  final int page;
  final int count;
  final VoidCallback? onPrevious;
  final VoidCallback? onNext;

  @override
  Widget build(BuildContext context) {
    final isLast = page >= count - 1;
    return Padding(
      padding: const EdgeInsets.fromLTRB(20, 4, 20, 12),
      child: SizedBox(
        height: 44,
        child: Stack(
          alignment: Alignment.center,
          children: [
            Align(
              alignment: Alignment.centerLeft,
              child: _RoundNavButton(icon: Icons.chevron_left_rounded, tooltip: 'Previous slide', onTap: onPrevious),
            ),
            Text(
              '${page + 1} / $count',
              style: const TextStyle(fontSize: 11.5, fontWeight: FontWeight.w700, letterSpacing: 0.4, color: gitLensMuted),
            ),
            Align(
              alignment: Alignment.centerRight,
              child: AnimatedOpacity(
                duration: const Duration(milliseconds: 200),
                opacity: isLast ? 0 : 1,
                child: IgnorePointer(
                  ignoring: isLast,
                  child: FilledButton(
                    onPressed: isLast ? null : onNext,
                    style: FilledButton.styleFrom(
                      backgroundColor: gitLensGreen,
                      foregroundColor: gitLensBackground,
                      disabledBackgroundColor: gitLensSurface,
                      disabledForegroundColor: gitLensMuted,
                      minimumSize: const Size(0, 42),
                      padding: const EdgeInsets.symmetric(horizontal: 16),
                      shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(999)),
                      textStyle: const TextStyle(fontSize: 13, fontWeight: FontWeight.w800),
                    ),
                    child: const Row(
                      mainAxisSize: MainAxisSize.min,
                      children: [
                        Text('Next'),
                        SizedBox(width: 6),
                        Icon(Icons.arrow_forward_rounded, size: 17),
                      ],
                    ),
                  ),
                ),
              ),
            ),
          ],
        ),
      ),
    );
  }
}

class _RoundNavButton extends StatelessWidget {
  const _RoundNavButton({required this.icon, required this.tooltip, this.onTap});

  final IconData icon;
  final String tooltip;
  final VoidCallback? onTap;

  @override
  Widget build(BuildContext context) {
    final enabled = onTap != null;
    return Tooltip(
      message: tooltip,
      excludeFromSemantics: true,
      child: Semantics(
        button: true,
        enabled: enabled,
        label: tooltip,
        child: Material(
          color: gitLensSurface.withValues(alpha: 0.75),
          shape: CircleBorder(
            side: BorderSide(color: enabled ? gitLensBorder : gitLensBorder.withValues(alpha: 0.4)),
          ),
          child: InkWell(
            customBorder: const CircleBorder(),
            onTap: onTap,
            child: SizedBox(
              width: 42,
              height: 42,
              child: Icon(icon, size: 23, color: enabled ? _ink : gitLensMuted.withValues(alpha: 0.35)),
            ),
          ),
        ),
      ),
    );
  }
}

// ---------------------------------------------------------------------------
// Shared slide building blocks
// ---------------------------------------------------------------------------

/// Vertically centered slide that can scroll if a small screen or large text
/// scale leaves less room than the content needs.
class _Slide extends StatelessWidget {
  const _Slide({required this.child});

  final Widget child;

  @override
  Widget build(BuildContext context) {
    return LayoutBuilder(
      builder: (context, constraints) {
        return SingleChildScrollView(
          physics: const ClampingScrollPhysics(),
          child: ConstrainedBox(
            constraints: BoxConstraints(minHeight: constraints.maxHeight),
            child: Padding(
              padding: const EdgeInsets.fromLTRB(24, 10, 24, 16),
              child: child,
            ),
          ),
        );
      },
    );
  }
}

class _ButtonContent extends StatelessWidget {
  const _ButtonContent({required this.icon, required this.label});

  final IconData icon;
  final String label;

  @override
  Widget build(BuildContext context) {
    return Row(
      mainAxisSize: MainAxisSize.min,
      children: [
        Icon(icon, size: 18),
        const SizedBox(width: 8),
        Flexible(
          child: Text(
            label,
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
          ),
        ),
      ],
    );
  }
}

class _Eyebrow extends StatelessWidget {
  const _Eyebrow(this.label);

  final String label;

  @override
  Widget build(BuildContext context) {
    return Text(
      label,
      textAlign: TextAlign.center,
      style: const TextStyle(fontSize: 10.5, fontWeight: FontWeight.w800, letterSpacing: 2.0, color: gitLensMuted),
    );
  }
}

class _EyebrowPill extends StatelessWidget {
  const _EyebrowPill({required this.label});

  final String label;

  @override
  Widget build(BuildContext context) {
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 13, vertical: 7),
      decoration: BoxDecoration(
        color: gitLensGreen.withValues(alpha: 0.10),
        borderRadius: BorderRadius.circular(999),
        border: Border.all(color: gitLensGreen.withValues(alpha: 0.35)),
      ),
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          const Icon(Icons.auto_awesome, size: 12, color: gitLensGreen),
          const SizedBox(width: 6),
          Text(label, style: const TextStyle(fontSize: 10, fontWeight: FontWeight.w800, letterSpacing: 1.7, color: _greenBright)),
        ],
      ),
    );
  }
}

class _MiniPill extends StatelessWidget {
  const _MiniPill({required this.icon, required this.label, this.accent});

  final IconData icon;
  final String label;
  final Color? accent;

  @override
  Widget build(BuildContext context) {
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 7),
      decoration: BoxDecoration(
        color: gitLensSurface.withValues(alpha: 0.8),
        borderRadius: BorderRadius.circular(999),
        border: Border.all(color: gitLensBorder),
      ),
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          Icon(icon, size: 13, color: accent ?? gitLensBlue),
          const SizedBox(width: 6),
          Flexible(
            child: Text(
              label,
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
              style: const TextStyle(fontSize: 11, fontWeight: FontWeight.w700, color: _ink),
            ),
          ),
        ],
      ),
    );
  }
}

class _GradientText extends StatelessWidget {
  const _GradientText(this.text, {required this.style, required this.colors, this.textAlign});

  final String text;
  final TextStyle style;
  final List<Color> colors;
  final TextAlign? textAlign;

  @override
  Widget build(BuildContext context) {
    return ShaderMask(
      shaderCallback: (bounds) => LinearGradient(
        begin: Alignment.topLeft,
        end: Alignment.bottomRight,
        colors: colors,
      ).createShader(bounds),
      blendMode: BlendMode.srcIn,
      child: Text(text, textAlign: textAlign, style: style.copyWith(color: Colors.white)),
    );
  }
}

/// Counts up from zero when it first appears.
class _CountUp extends StatelessWidget {
  const _CountUp({required this.value, required this.style, this.formatter, this.colors});

  final int value;
  final TextStyle style;
  final String Function(int)? formatter;
  final List<Color>? colors;

  @override
  Widget build(BuildContext context) {
    return TweenAnimationBuilder<double>(
      tween: Tween(begin: 0, end: value.toDouble()),
      duration: const Duration(milliseconds: 900),
      curve: Curves.easeOutCubic,
      builder: (context, animated, _) {
        final label = formatter?.call(animated.round()) ?? '${animated.round()}';
        if (colors == null) return Text(label, style: style);
        return _GradientText(label, style: style, colors: colors!);
      },
    );
  }
}

// ---------------------------------------------------------------------------
// Slides
// ---------------------------------------------------------------------------

class _CoverSlide extends StatelessWidget {
  const _CoverSlide({required this.stats, required this.year});

  final YearStats stats;
  final int year;

  @override
  Widget build(BuildContext context) {
    final repoCount = stats.topRepos.length;
    return _Slide(
      child: Column(
        mainAxisAlignment: MainAxisAlignment.center,
        children: [
          const _EyebrowPill(label: 'YEAR IN REVIEW'),
          const SizedBox(height: 22),
          FittedBox(
            fit: BoxFit.scaleDown,
            child: _GradientText(
              '$year',
              style: const TextStyle(fontSize: 112, fontWeight: FontWeight.w900, height: 0.92, letterSpacing: -5),
              colors: const [_greenBright, gitLensGreen, gitLensBlue],
            ),
          ),
          const SizedBox(height: 10),
          Text(
            'GitLens Wrapped $year',
            textAlign: TextAlign.center,
            style: const TextStyle(fontSize: 20, fontWeight: FontWeight.w800, letterSpacing: -0.2, color: _ink),
          ),
          const SizedBox(height: 12),
          ConstrainedBox(
            constraints: const BoxConstraints(maxWidth: 300),
            child: const Text(
              'A look back at everything you shipped — the streaks, the big days, and the repositories that kept you busy.',
              textAlign: TextAlign.center,
              style: TextStyle(fontSize: 13.5, color: gitLensMuted, height: 1.5),
            ),
          ),
          const SizedBox(height: 26),
          Wrap(
            alignment: WrapAlignment.center,
            spacing: 8,
            runSpacing: 8,
            children: [
              _MiniPill(icon: Icons.commit_rounded, label: '${_formatCount(stats.totalCommits)} commits', accent: gitLensGreen),
              _MiniPill(icon: Icons.calendar_today_rounded, label: '${stats.activeDays} active days'),
              if (repoCount > 0)
                _MiniPill(
                  icon: Icons.folder_outlined,
                  label: '$repoCount repo${repoCount == 1 ? '' : 's'}',
                  accent: _purple,
                ),
            ],
          ),
          const SizedBox(height: 28),
          const Wrap(
            alignment: WrapAlignment.center,
            crossAxisAlignment: WrapCrossAlignment.center,
            spacing: 6,
            children: [
              Icon(Icons.swipe_rounded, size: 15, color: gitLensMuted),
              Text('Swipe or tap Next to begin', style: TextStyle(fontSize: 11.5, color: gitLensMuted, letterSpacing: 0.2)),
            ],
          ),
        ],
      ),
    );
  }
}

class _TotalSlide extends StatelessWidget {
  const _TotalSlide({required this.stats, required this.year});

  final YearStats stats;
  final int year;

  @override
  Widget build(BuildContext context) {
    final repoCount = stats.topRepos.length;
    final supporting = repoCount > 0
        ? 'commits pushed across $repoCount tracked repo${repoCount == 1 ? '' : 's'}'
        : 'commits across ${stats.activeDays} active day${stats.activeDays == 1 ? '' : 's'}';
    final chips = <Widget>[
      if (stats.activeDays > 0) _MiniPill(icon: Icons.calendar_today_rounded, label: '${stats.activeDays} active days'),
      if (stats.longestStreak > 0)
        _MiniPill(icon: Icons.local_fire_department_rounded, label: '${stats.longestStreak}-day streak', accent: _amber),
      if (stats.busiestWeekday.isNotEmpty)
        _MiniPill(
          icon: Icons.bolt_rounded,
          label: '${_capitalize(stats.busiestWeekday.trim())}s hit hardest',
          accent: gitLensGreen,
        ),
    ];
    return _Slide(
      child: Column(
        mainAxisAlignment: MainAxisAlignment.center,
        children: [
          const _Eyebrow('TOTAL COMMITS'),
          const SizedBox(height: 12),
          FittedBox(
            fit: BoxFit.scaleDown,
            child: _CountUp(
              value: stats.totalCommits,
              formatter: _formatCount,
              style: const TextStyle(fontSize: 104, fontWeight: FontWeight.w900, height: 0.95, letterSpacing: -4),
              colors: const [_greenBright, gitLensGreen, gitLensBlue],
            ),
          ),
          const SizedBox(height: 12),
          Text(
            supporting,
            textAlign: TextAlign.center,
            style: const TextStyle(fontSize: 15, fontWeight: FontWeight.w600, color: _ink, height: 1.35),
          ),
          const SizedBox(height: 6),
          Text(
            'every commit tells a story from $year',
            textAlign: TextAlign.center,
            style: const TextStyle(fontSize: 12.5, color: gitLensMuted, height: 1.4),
          ),
          if (chips.isNotEmpty) ...[
            const SizedBox(height: 24),
            Wrap(alignment: WrapAlignment.center, spacing: 8, runSpacing: 8, children: chips),
          ],
        ],
      ),
    );
  }
}

class _ConsistencySlide extends StatelessWidget {
  const _ConsistencySlide({required this.stats, required this.year});

  final YearStats stats;
  final int year;

  @override
  Widget build(BuildContext context) {
    final daysInYear = _daysInYear(year);
    final activeFraction = daysInYear <= 0 ? 0.0 : (stats.activeDays / daysInYear).clamp(0.0, 1.0).toDouble();
    return _Slide(
      child: Column(
        mainAxisAlignment: MainAxisAlignment.center,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          const _Eyebrow('CONSISTENCY'),
          const SizedBox(height: 10),
          const Text('You kept showing up.', textAlign: TextAlign.center, style: _headlineStyle),
          const SizedBox(height: 8),
          Text(
            '${_formatCount(stats.activeDays)} of $daysInYear days had at least one commit.',
            textAlign: TextAlign.center,
            style: const TextStyle(fontSize: 13, color: gitLensMuted, height: 1.45),
          ),
          const SizedBox(height: 24),
          Row(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Expanded(
                child: _StatCard(
                  icon: Icons.calendar_month_rounded,
                  value: '${stats.activeDays}',
                  label: 'Active days',
                  footer: '${(activeFraction * 100).round()}% of the year',
                  color: gitLensBlue,
                ),
              ),
              const SizedBox(width: 10),
              Expanded(
                child: _StatCard(
                  icon: Icons.local_fire_department_rounded,
                  value: '${stats.longestStreak}',
                  label: 'Longest streak',
                  footer: stats.longestStreak == 1 ? 'day in a row' : 'days in a row',
                  color: _amber,
                ),
              ),
              const SizedBox(width: 10),
              Expanded(
                child: _StatCard(
                  icon: Icons.bolt_rounded,
                  value: '${stats.currentStreak}',
                  label: 'Current streak',
                  footer: stats.currentStreak == 1 ? 'day right now' : 'days right now',
                  color: gitLensGreen,
                ),
              ),
            ],
          ),
          const SizedBox(height: 20),
          _YearProgressBar(fraction: activeFraction),
        ],
      ),
    );
  }
}

class _StatCard extends StatelessWidget {
  const _StatCard({
    required this.icon,
    required this.value,
    required this.label,
    required this.footer,
    required this.color,
  });

  final IconData icon;
  final String value;
  final String label;
  final String footer;
  final Color color;

  @override
  Widget build(BuildContext context) {
    return ConstrainedBox(
      constraints: const BoxConstraints(minHeight: 148),
      child: Container(
        padding: const EdgeInsets.fromLTRB(7, 14, 7, 13),
        decoration: BoxDecoration(
          gradient: LinearGradient(
            begin: Alignment.topCenter,
            end: Alignment.bottomCenter,
            colors: [
              Color.lerp(gitLensSurface, color, 0.12)!,
              gitLensSurface.withValues(alpha: 0.9),
            ],
          ),
          borderRadius: BorderRadius.circular(18),
          border: Border.all(color: color.withValues(alpha: 0.32)),
        ),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          mainAxisAlignment: MainAxisAlignment.center,
          children: [
            Container(
              width: 32,
              height: 32,
              decoration: BoxDecoration(shape: BoxShape.circle, color: color.withValues(alpha: 0.14)),
              child: Icon(icon, size: 17, color: color),
            ),
            const SizedBox(height: 10),
            FittedBox(
              fit: BoxFit.scaleDown,
              child: Text(
                value,
                style: TextStyle(fontSize: 26, fontWeight: FontWeight.w900, height: 1, color: color, letterSpacing: -0.8),
              ),
            ),
            const SizedBox(height: 5),
            Text(
              label,
              textAlign: TextAlign.center,
              style: const TextStyle(fontSize: 11, fontWeight: FontWeight.w700, color: _ink, height: 1.2),
            ),
            const SizedBox(height: 2),
            Text(
              footer,
              textAlign: TextAlign.center,
              style: const TextStyle(fontSize: 9.5, color: gitLensMuted, height: 1.2),
            ),
          ],
        ),
      ),
    );
  }
}

class _YearProgressBar extends StatelessWidget {
  const _YearProgressBar({required this.fraction});

  final double fraction;

  @override
  Widget build(BuildContext context) {
    return Container(
      padding: const EdgeInsets.fromLTRB(14, 12, 14, 12),
      decoration: BoxDecoration(
        color: gitLensSurface.withValues(alpha: 0.72),
        borderRadius: BorderRadius.circular(14),
        border: Border.all(color: gitLensBorder),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            children: [
              const Icon(Icons.insights_rounded, size: 14, color: gitLensBlue),
              const SizedBox(width: 7),
              const Expanded(
                child: Text('Days with commits', style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w700, color: _ink)),
              ),
              Text(
                '${(fraction * 100).round()}%',
                style: const TextStyle(fontSize: 11.5, fontWeight: FontWeight.w800, color: gitLensBlue),
              ),
            ],
          ),
          const SizedBox(height: 9),
          ClipRRect(
            borderRadius: BorderRadius.circular(999),
            child: SizedBox(
              height: 7,
              child: Stack(
                fit: StackFit.expand,
                children: [
                  Container(color: gitLensBorder.withValues(alpha: 0.55)),
                  FractionallySizedBox(
                    alignment: Alignment.centerLeft,
                    widthFactor: fraction,
                    child: Container(
                      decoration: const BoxDecoration(
                        gradient: LinearGradient(colors: [gitLensGreen, gitLensBlue]),
                      ),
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
}

class _PeakSlide extends StatelessWidget {
  const _PeakSlide({required this.stats});

  final YearStats stats;

  @override
  Widget build(BuildContext context) {
    final peak = stats.mostActiveDay;
    final weekday = _capitalize(stats.busiestWeekday.trim());
    final weekdayIndex = _weekdayIndexOf(weekday);
    return _Slide(
      child: Column(
        mainAxisAlignment: MainAxisAlignment.center,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          const _Eyebrow('PEAK DAY'),
          const SizedBox(height: 10),
          const Text('Your biggest day.', textAlign: TextAlign.center, style: _headlineStyle),
          const SizedBox(height: 20),
          if (peak != null && peak.count > 0) ...[
            FittedBox(
              fit: BoxFit.scaleDown,
              child: _GradientText(
                _friendlyDate(peak.date),
                style: const TextStyle(fontSize: 58, fontWeight: FontWeight.w900, height: 1.0, letterSpacing: -2.2),
                colors: const [_greenBright, gitLensGreen, gitLensBlue],
              ),
            ),
            const SizedBox(height: 10),
            Row(
              mainAxisAlignment: MainAxisAlignment.center,
              children: [
                Text(
                  _formatCount(peak.count),
                  style: const TextStyle(fontSize: 26, fontWeight: FontWeight.w900, color: _ink, letterSpacing: -0.8),
                ),
                const SizedBox(width: 7),
                const Flexible(
                  child: Text(
                    'commits in a single day',
                    style: TextStyle(fontSize: 13.5, fontWeight: FontWeight.w500, color: gitLensMuted),
                  ),
                ),
              ],
            ),
          ] else
            Container(
              padding: const EdgeInsets.symmetric(horizontal: 20, vertical: 22),
              decoration: _cardDecoration,
              child: const Text(
                'No single day stood out this year — your commits were spread evenly.',
                textAlign: TextAlign.center,
                style: TextStyle(fontSize: 13.5, color: gitLensMuted, height: 1.45),
              ),
            ),
          const SizedBox(height: 26),
          Container(
            padding: const EdgeInsets.fromLTRB(16, 16, 16, 14),
            decoration: BoxDecoration(
              gradient: LinearGradient(
                begin: Alignment.topLeft,
                end: Alignment.bottomRight,
                colors: [
                  gitLensSurface.withValues(alpha: 0.92),
                  gitLensSurfaceRaised.withValues(alpha: 0.86),
                ],
              ),
              borderRadius: BorderRadius.circular(20),
              border: Border.all(color: gitLensBorder),
            ),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Row(
                  children: [
                    Container(
                      padding: const EdgeInsets.all(7),
                      decoration: BoxDecoration(
                        color: _amber.withValues(alpha: 0.14),
                        borderRadius: BorderRadius.circular(9),
                      ),
                      child: const Icon(Icons.bolt_rounded, size: 15, color: _amber),
                    ),
                    const SizedBox(width: 9),
                    Expanded(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          const Text(
                            'BUSIEST WEEKDAY',
                            style: TextStyle(fontSize: 9.5, fontWeight: FontWeight.w800, letterSpacing: 1.4, color: gitLensMuted),
                          ),
                          const SizedBox(height: 2),
                          Text(
                            weekday.isEmpty ? 'No standout weekday yet' : weekday,
                            style: const TextStyle(fontSize: 16, fontWeight: FontWeight.w800, color: _ink),
                          ),
                        ],
                      ),
                    ),
                  ],
                ),
                const SizedBox(height: 14),
                Row(
                  children: List.generate(7, (i) {
                    final active = i == weekdayIndex;
                    return Expanded(
                      child: Padding(
                        padding: EdgeInsets.only(right: i == 6 ? 0 : 5),
                        child: AnimatedContainer(
                          duration: const Duration(milliseconds: 260),
                          height: 34,
                          alignment: Alignment.center,
                          decoration: BoxDecoration(
                            gradient: active
                                ? LinearGradient(colors: [_amber, _amber.withValues(alpha: 0.62)])
                                : null,
                            color: active ? null : gitLensBackground.withValues(alpha: 0.55),
                            borderRadius: BorderRadius.circular(9),
                            border: Border.all(
                              color: active ? _amber : gitLensBorder.withValues(alpha: 0.8),
                            ),
                          ),
                          child: Text(
                            _weekdayLetters[i],
                            style: TextStyle(
                              fontSize: 11.5,
                              fontWeight: FontWeight.w800,
                              color: active ? gitLensBackground : gitLensMuted,
                            ),
                          ),
                        ),
                      ),
                    );
                  }),
                ),
              ],
            ),
          ),
        ],
      ),
    );
  }
}

class _MonthlySlide extends StatelessWidget {
  const _MonthlySlide({required this.stats});

  final YearStats stats;

  @override
  Widget build(BuildContext context) {
    final totals = List<int>.generate(
      12,
      (i) => i < stats.monthlyTotals.length ? math.max(0, stats.monthlyTotals[i]) : 0,
    );
    final maxTotal = totals.fold<int>(0, (best, value) => value > best ? value : best);
    var bestIndex = 0;
    for (var i = 1; i < totals.length; i++) {
      if (totals[i] > totals[bestIndex]) bestIndex = i;
    }
    final hasData = maxTotal > 0;
    return _Slide(
      child: Column(
        mainAxisAlignment: MainAxisAlignment.center,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          const _Eyebrow('MONTHLY RHYTHM'),
          const SizedBox(height: 10),
          const Text('How your year flowed.', textAlign: TextAlign.center, style: _headlineStyle),
          const SizedBox(height: 8),
          const Text(
            'Twelve months, one commit graph.',
            textAlign: TextAlign.center,
            style: TextStyle(fontSize: 13, color: gitLensMuted, height: 1.4),
          ),
          const SizedBox(height: 18),
          Container(
            padding: const EdgeInsets.fromLTRB(12, 16, 12, 12),
            decoration: _cardDecoration,
            child: hasData
                ? Column(
                    children: [
                      SizedBox(
                        height: 150,
                        child: Row(
                          crossAxisAlignment: CrossAxisAlignment.end,
                          children: [
                            for (var i = 0; i < 12; i++) ...[
                              if (i > 0) const SizedBox(width: 3),
                              Expanded(
                                child: _MonthBar(
                                  value: totals[i],
                                  maxValue: maxTotal,
                                  letter: _monthLetters[i],
                                  monthName: _monthNames[i],
                                  isBest: i == bestIndex,
                                ),
                              ),
                            ],
                          ],
                        ),
                      ),
                      const SizedBox(height: 12),
                      const Divider(height: 1),
                      const SizedBox(height: 12),
                      Row(
                        children: [
                          Container(
                            padding: const EdgeInsets.all(7),
                            decoration: BoxDecoration(
                              color: gitLensGreen.withValues(alpha: 0.14),
                              borderRadius: BorderRadius.circular(9),
                            ),
                            child: const Icon(Icons.emoji_events_rounded, size: 15, color: gitLensGreen),
                          ),
                          const SizedBox(width: 9),
                          Expanded(
                            child: Text.rich(
                              TextSpan(
                                style: const TextStyle(fontSize: 12.5, color: gitLensMuted, height: 1.35),
                                children: [
                                  const TextSpan(text: 'Best month: '),
                                  TextSpan(
                                    text: _monthNames[bestIndex],
                                    style: const TextStyle(color: _ink, fontWeight: FontWeight.w800),
                                  ),
                                  TextSpan(
                                    text:
                                        ' with ${_formatCount(totals[bestIndex])} commit${totals[bestIndex] == 1 ? '' : 's'}',
                                  ),
                                ],
                              ),
                            ),
                          ),
                        ],
                      ),
                    ],
                  )
                : const Padding(
                    padding: EdgeInsets.symmetric(vertical: 28),
                    child: Text(
                      'No monthly breakdown for this year yet.',
                      textAlign: TextAlign.center,
                      style: TextStyle(fontSize: 12.5, color: gitLensMuted),
                    ),
                  ),
          ),
        ],
      ),
    );
  }
}

class _MonthBar extends StatelessWidget {
  const _MonthBar({
    required this.value,
    required this.maxValue,
    required this.letter,
    required this.monthName,
    required this.isBest,
  });

  final int value;
  final int maxValue;
  final String letter;
  final String monthName;
  final bool isBest;

  @override
  Widget build(BuildContext context) {
    final ratio = maxValue <= 0 ? 0.0 : (value / maxValue).clamp(0.0, 1.0).toDouble();
    const barMax = 96.0;
    final targetHeight = value <= 0 ? 3.0 : 8.0 + ratio * (barMax - 8.0);
    return Semantics(
      label: '$monthName: $value commit${value == 1 ? '' : 's'}',
      excludeSemantics: true,
      child: Column(
        mainAxisAlignment: MainAxisAlignment.end,
        children: [
          SizedBox(
            height: 12,
            child: TweenAnimationBuilder<double>(
              tween: Tween(begin: 0, end: 1),
              duration: const Duration(milliseconds: 650),
              curve: Curves.easeOutCubic,
              builder: (context, t, _) => Opacity(
                opacity: value > 0 ? t : 0,
                child: FittedBox(
                  fit: BoxFit.scaleDown,
                  child: Text(
                    _formatCount(value),
                    style: TextStyle(
                      fontSize: 8.5,
                      fontWeight: isBest ? FontWeight.w800 : FontWeight.w600,
                      color: isBest ? _greenBright : gitLensMuted,
                    ),
                  ),
                ),
              ),
            ),
          ),
          const SizedBox(height: 3),
          TweenAnimationBuilder<double>(
            tween: Tween(begin: 0, end: 1),
            duration: const Duration(milliseconds: 750),
            curve: Curves.easeOutCubic,
            builder: (context, t, _) {
              final height = value <= 0 ? 3.0 : 8.0 + (targetHeight - 8.0) * t;
              return Container(
                height: height,
                decoration: BoxDecoration(
                  gradient: value <= 0
                      ? null
                      : LinearGradient(
                          begin: Alignment.bottomCenter,
                          end: Alignment.topCenter,
                          colors: isBest
                              ? [_greenBright, gitLensGreen]
                              : [gitLensBlue.withValues(alpha: 0.35), gitLensBlue.withValues(alpha: 0.85)],
                        ),
                  color: value <= 0 ? gitLensBorder.withValues(alpha: 0.6) : null,
                  borderRadius: BorderRadius.circular(4),
                  boxShadow: isBest && value > 0
                      ? [BoxShadow(color: gitLensGreen.withValues(alpha: 0.35), blurRadius: 10, spreadRadius: 1)]
                      : null,
                ),
              );
            },
          ),
          const SizedBox(height: 7),
          Text(
            letter,
            style: TextStyle(
              fontSize: 9.5,
              fontWeight: isBest ? FontWeight.w900 : FontWeight.w600,
              color: isBest ? _ink : gitLensMuted,
            ),
          ),
        ],
      ),
    );
  }
}

class _TopReposSlide extends StatelessWidget {
  const _TopReposSlide({required this.stats, required this.year});

  final YearStats stats;
  final int year;

  static const _rankColors = [gitLensGreen, gitLensBlue, _purple, _amber, Color(0xFF79C0FF)];

  @override
  Widget build(BuildContext context) {
    final repos = stats.topRepos.take(5).toList();
    final extra = stats.topRepos.length - repos.length;
    return _Slide(
      child: Column(
        mainAxisAlignment: MainAxisAlignment.center,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          const _Eyebrow('TOP REPOS'),
          const SizedBox(height: 10),
          const Text('Where the work lived.', textAlign: TextAlign.center, style: _headlineStyle),
          const SizedBox(height: 8),
          const Text(
            'Your most active repositories and how much of the year each one carried.',
            textAlign: TextAlign.center,
            style: TextStyle(fontSize: 13, color: gitLensMuted, height: 1.45),
          ),
          const SizedBox(height: 20),
          if (repos.isEmpty)
            Container(
              padding: const EdgeInsets.all(20),
              decoration: _cardDecoration,
              child: Text(
                'No repository breakdown for $year yet.',
                textAlign: TextAlign.center,
                style: const TextStyle(fontSize: 12.5, color: gitLensMuted),
              ),
            )
          else
            Container(
              padding: const EdgeInsets.fromLTRB(16, 6, 16, 6),
              decoration: _cardDecoration,
              child: Column(
                children: [
                  for (var i = 0; i < repos.length; i++) ...[
                    if (i > 0) const Divider(height: 1),
                    _RepoRow(
                      rank: i + 1,
                      repo: repos[i],
                      totalCommits: stats.totalCommits,
                      color: _rankColors[i % _rankColors.length],
                    ),
                  ],
                  if (extra > 0) ...[
                    const Divider(height: 1),
                    Padding(
                      padding: const EdgeInsets.symmetric(vertical: 10),
                      child: Text(
                        '+$extra more repo${extra == 1 ? '' : 's'} also had commits in $year',
                        textAlign: TextAlign.center,
                        style: const TextStyle(fontSize: 11, color: gitLensMuted),
                      ),
                    ),
                  ],
                ],
              ),
            ),
        ],
      ),
    );
  }
}

class _RepoRow extends StatelessWidget {
  const _RepoRow({required this.rank, required this.repo, required this.totalCommits, required this.color});

  final int rank;
  final YearTopRepo repo;
  final int totalCommits;
  final Color color;

  @override
  Widget build(BuildContext context) {
    final share = totalCommits <= 0 ? 0.0 : (repo.commits / totalCommits).clamp(0.0, 1.0).toDouble();
    final pct = share * 100;
    final pctLabel = pct == 0 || pct >= 10 ? '${pct.toStringAsFixed(0)}%' : '${pct.toStringAsFixed(1)}%';
    final name = repo.fullName.isEmpty ? 'Unknown repo' : repo.fullName;
    return Semantics(
      label: '$name: ${_formatCount(repo.commits)} commits, $pctLabel of all commits',
      excludeSemantics: true,
      child: Padding(
        padding: const EdgeInsets.symmetric(vertical: 10),
        child: Row(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            SizedBox(
              width: 24,
              child: Padding(
                padding: const EdgeInsets.only(top: 1.5),
                child: Text(
                  rank.toString().padLeft(2, '0'),
                  style: TextStyle(fontSize: 10.5, fontWeight: FontWeight.w900, letterSpacing: 0.4, color: color),
                ),
              ),
            ),
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Row(
                    children: [
                      Expanded(
                        child: Text(
                          name,
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: const TextStyle(fontSize: 13, fontWeight: FontWeight.w700, color: _ink),
                        ),
                      ),
                      const SizedBox(width: 8),
                      Text(
                        _formatCount(repo.commits),
                        style: const TextStyle(fontSize: 12.5, fontWeight: FontWeight.w800, color: _ink),
                      ),
                      const SizedBox(width: 5),
                      Text(
                        pctLabel,
                        style: const TextStyle(fontSize: 10.5, fontWeight: FontWeight.w600, color: gitLensMuted),
                      ),
                    ],
                  ),
                  const SizedBox(height: 7),
                  ClipRRect(
                    borderRadius: BorderRadius.circular(999),
                    child: SizedBox(
                      height: 7,
                      child: Stack(
                        fit: StackFit.expand,
                        children: [
                          Container(color: gitLensBorder.withValues(alpha: 0.45)),
                          TweenAnimationBuilder<double>(
                            tween: Tween(begin: 0, end: share),
                            duration: const Duration(milliseconds: 700),
                            curve: Curves.easeOutCubic,
                            builder: (context, widthFactor, _) => FractionallySizedBox(
                              alignment: Alignment.centerLeft,
                              widthFactor: widthFactor,
                              child: Container(
                                decoration: BoxDecoration(
                                  gradient: LinearGradient(
                                    colors: [color.withValues(alpha: 0.55), color],
                                  ),
                                ),
                              ),
                            ),
                          ),
                        ],
                      ),
                    ),
                  ),
                ],
              ),
            ),
          ],
        ),
      ),
    );
  }
}

class _HeatmapSlide extends StatelessWidget {
  const _HeatmapSlide({required this.stats, required this.year});

  final YearStats stats;
  final int year;

  @override
  Widget build(BuildContext context) {
    final hasDaily = stats.dailyCounts.isNotEmpty;
    final peak = stats.mostActiveDay;
    return _Slide(
      child: Column(
        mainAxisAlignment: MainAxisAlignment.center,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          const _Eyebrow('THE DAILY GRID'),
          const SizedBox(height: 10),
          const Text('Every day left a mark.', textAlign: TextAlign.center, style: _headlineStyle),
          const SizedBox(height: 8),
          Text(
            '${_formatCount(stats.activeDays)} active days across $year, one square at a time.',
            textAlign: TextAlign.center,
            style: const TextStyle(fontSize: 13, color: gitLensMuted, height: 1.4),
          ),
          const SizedBox(height: 18),
          Container(
            padding: const EdgeInsets.fromLTRB(14, 16, 14, 14),
            decoration: BoxDecoration(
              color: gitLensBackground.withValues(alpha: 0.72),
              borderRadius: BorderRadius.circular(20),
              border: Border.all(color: gitLensBorder),
            ),
            child: hasDaily
                ? Column(
                    crossAxisAlignment: CrossAxisAlignment.stretch,
                    children: [
                      _HeatmapGrid(dailyCounts: stats.dailyCounts, year: year),
                      const SizedBox(height: 12),
                      const Row(
                        children: [
                          Expanded(
                            child: Text(
                              '1 column = 1 week · rows run Sun → Sat',
                              style: TextStyle(fontSize: 9.5, color: gitLensMuted, height: 1.25),
                            ),
                          ),
                          SizedBox(width: 8),
                          _HeatLegend(),
                        ],
                      ),
                    ],
                  )
                : Padding(
                    padding: const EdgeInsets.symmetric(vertical: 26),
                    child: Text(
                      'No daily breakdown available for $year yet.',
                      textAlign: TextAlign.center,
                      style: const TextStyle(fontSize: 12.5, color: gitLensMuted),
                    ),
                  ),
          ),
          if (peak != null && peak.count > 0) ...[
            const SizedBox(height: 14),
            Center(
              child: _MiniPill(
                icon: Icons.bolt_rounded,
                label: 'Brightest day: ${_friendlyDate(peak.date)} · ${_formatCount(peak.count)} commits',
                accent: _greenBright,
              ),
            ),
          ],
        ],
      ),
    );
  }
}

class _HeatLegend extends StatelessWidget {
  const _HeatLegend();

  @override
  Widget build(BuildContext context) {
    return Semantics(
      label: 'Color scale from fewer to more commits',
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          const Text('Less', style: TextStyle(fontSize: 9.5, color: gitLensMuted)),
          const SizedBox(width: 5),
          for (final color in _heatColors) ...[
            Container(
              width: 8,
              height: 8,
              decoration: BoxDecoration(
                color: color,
                borderRadius: BorderRadius.circular(2),
                border: color == _heatColors.first ? Border.all(color: gitLensBorder) : null,
              ),
            ),
            const SizedBox(width: 2.5),
          ],
          const SizedBox(width: 2.5),
          const Text('More', style: TextStyle(fontSize: 9.5, color: gitLensMuted)),
        ],
      ),
    );
  }
}

class _HeatmapGrid extends StatelessWidget {
  const _HeatmapGrid({required this.dailyCounts, required this.year});

  final Map<String, int> dailyCounts;
  final int year;

  @override
  Widget build(BuildContext context) {
    final start = DateTime.utc(year, 1, 1);
    final totalDays = DateTime.utc(year + 1, 1, 1).difference(start).inDays;
    final counts = List<int>.generate(totalDays, (i) {
      final date = start.add(Duration(days: i));
      final key =
          '${date.year.toString().padLeft(4, '0')}-${date.month.toString().padLeft(2, '0')}-${date.day.toString().padLeft(2, '0')}';
      return math.max(0, dailyCounts[key] ?? 0);
    });
    final startDow = start.weekday % 7; // Sunday = 0
    final weeks = ((totalDays + startDow - 1) ~/ 7) + 1;
    final firstHalfWeeks = (weeks + 1) ~/ 2;
    final quartiles = _quartiles(counts);
    return Semantics(
      label: 'Contribution heatmap for $year: ${counts.where((c) => c > 0).length} active days',
      child: LayoutBuilder(
        builder: (context, constraints) {
          final width = constraints.maxWidth;
          const gap = 2.0;
          const labelHeight = 16.0;
          const blockGap = 10.0;
          final cols = math.max(1, firstHalfWeeks);
          final naturalCell = (width - (cols - 1) * gap) / cols;
          final cell = naturalCell.clamp(2.0, 14.0).toDouble();
          final gridWidth = cols * cell + (cols - 1) * gap;
          final leftOffset = math.max(0.0, (width - gridWidth) / 2);
          final blockHeight = 7 * cell + 6 * gap;
          final height = 2 * (labelHeight + blockHeight) + blockGap;
          return SizedBox(
            width: width,
            height: height,
            child: CustomPaint(
              painter: _HeatmapPainter(
                counts: counts,
                startDow: startDow,
                weeks: weeks,
                firstHalfWeeks: firstHalfWeeks,
                cell: cell,
                gap: gap,
                leftOffset: leftOffset,
                labelHeight: labelHeight,
                blockGap: blockGap,
                blockHeight: blockHeight,
                quartiles: quartiles,
              ),
            ),
          );
        },
      ),
    );
  }
}

List<int> _quartiles(List<int> counts) {
  final positives = counts.where((c) => c > 0).toList()..sort();
  if (positives.isEmpty) return const [0, 0, 0];
  return [
    positives[(positives.length * 0.25).floor()],
    positives[(positives.length * 0.5).floor()],
    positives[(positives.length * 0.75).floor()],
  ];
}

Color _heatColorFor(int count, List<int> quartiles) {
  if (count <= 0) return _heatColors[0];
  if (count <= quartiles[0]) return _heatColors[1];
  if (count <= quartiles[1]) return _heatColors[2];
  if (count <= quartiles[2]) return _heatColors[3];
  return _heatColors[4];
}

class _HeatmapPainter extends CustomPainter {
  const _HeatmapPainter({
    required this.counts,
    required this.startDow,
    required this.weeks,
    required this.firstHalfWeeks,
    required this.cell,
    required this.gap,
    required this.leftOffset,
    required this.labelHeight,
    required this.blockGap,
    required this.blockHeight,
    required this.quartiles,
  });

  final List<int> counts;
  final int startDow;
  final int weeks;
  final int firstHalfWeeks;
  final double cell;
  final double gap;
  final double leftOffset;
  final double labelHeight;
  final double blockGap;
  final double blockHeight;
  final List<int> quartiles;

  @override
  void paint(Canvas canvas, Size size) {
    _drawHalf(
      canvas,
      startWeek: 0,
      endWeek: math.min(firstHalfWeeks, weeks),
      labelTop: 0,
      gridTop: labelHeight,
      label: 'JAN – JUN',
    );
    final secondTop = labelHeight + blockHeight + blockGap;
    _drawHalf(
      canvas,
      startWeek: math.min(firstHalfWeeks, weeks),
      endWeek: weeks,
      labelTop: secondTop,
      gridTop: secondTop + labelHeight,
      label: 'JUL – DEC',
    );
  }

  void _drawHalf(
    Canvas canvas, {
    required int startWeek,
    required int endWeek,
    required double labelTop,
    required double gridTop,
    required String label,
  }) {
    final labelPainter = TextPainter(
      text: TextSpan(
        text: label,
        style: const TextStyle(
          fontSize: 9.5,
          fontWeight: FontWeight.w800,
          letterSpacing: 1.2,
          color: gitLensMuted,
        ),
      ),
      textDirection: TextDirection.ltr,
    )..layout();
    labelPainter.paint(canvas, Offset(leftOffset, labelTop + (labelHeight - labelPainter.height) / 2));

    final paint = Paint()..isAntiAlias = true;
    final radius = Radius.circular(math.max(1.0, cell * 0.22));
    for (var i = 0; i < counts.length; i++) {
      final week = (i + startDow) ~/ 7;
      if (week < startWeek || week >= endWeek) continue;
      final dow = (i + startDow) % 7;
      final col = week - startWeek;
      final left = leftOffset + col * (cell + gap);
      final top = gridTop + dow * (cell + gap);
      paint.color = _heatColorFor(counts[i], quartiles);
      canvas.drawRRect(
        RRect.fromRectAndRadius(Rect.fromLTWH(left, top, cell, cell), radius),
        paint,
      );
    }
  }

  @override
  bool shouldRepaint(covariant _HeatmapPainter oldDelegate) {
    return oldDelegate.counts != counts ||
        oldDelegate.cell != cell ||
        oldDelegate.weeks != weeks ||
        oldDelegate.firstHalfWeeks != firstHalfWeeks;
  }
}

class _FinaleSlide extends StatelessWidget {
  const _FinaleSlide({
    required this.year,
    required this.recap,
    required this.onShare,
    required this.onBack,
  });

  final int year;
  final String recap;
  final VoidCallback onShare;
  final VoidCallback onBack;

  @override
  Widget build(BuildContext context) {
    return _Slide(
      child: Column(
        mainAxisAlignment: MainAxisAlignment.center,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          const _Eyebrow('THAT’S A WRAP'),
          const SizedBox(height: 12),
          FittedBox(
            fit: BoxFit.scaleDown,
            child: _GradientText(
              'That’s a wrap on $year.',
              style: const TextStyle(fontSize: 32, fontWeight: FontWeight.w900, height: 1.05, letterSpacing: -1.1),
              colors: const [_greenBright, gitLensGreen, gitLensBlue],
              textAlign: TextAlign.center,
            ),
          ),
          const SizedBox(height: 22),
          Container(
            padding: const EdgeInsets.all(18),
            decoration: BoxDecoration(
              gradient: LinearGradient(
                begin: Alignment.topLeft,
                end: Alignment.bottomRight,
                colors: [
                  gitLensSurface.withValues(alpha: 0.95),
                  gitLensSurfaceRaised.withValues(alpha: 0.85),
                ],
              ),
              borderRadius: BorderRadius.circular(20),
              border: Border.all(color: gitLensBorder),
            ),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Row(
                  children: [
                    Container(
                      padding: const EdgeInsets.all(6),
                      decoration: BoxDecoration(
                        color: gitLensGreen.withValues(alpha: 0.14),
                        borderRadius: BorderRadius.circular(8),
                      ),
                      child: const Icon(Icons.auto_awesome, size: 14, color: gitLensGreen),
                    ),
                    const SizedBox(width: 8),
                    const Text(
                      'YOUR RECAP',
                      style: TextStyle(fontSize: 9.5, fontWeight: FontWeight.w800, letterSpacing: 1.5, color: gitLensMuted),
                    ),
                  ],
                ),
                const SizedBox(height: 12),
                Text(
                  recap,
                  style: const TextStyle(fontSize: 14.5, fontWeight: FontWeight.w500, color: _ink, height: 1.5),
                ),
              ],
            ),
          ),
          const SizedBox(height: 20),
          FilledButton(
            onPressed: onShare,
            style: FilledButton.styleFrom(
              backgroundColor: gitLensGreen,
              foregroundColor: gitLensBackground,
              minimumSize: const Size.fromHeight(50),
              padding: const EdgeInsets.symmetric(horizontal: 16),
              shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(16)),
              textStyle: const TextStyle(fontSize: 14, fontWeight: FontWeight.w800),
            ),
            child: const _ButtonContent(icon: Icons.share_rounded, label: 'Share recap'),
          ),
          const SizedBox(height: 10),
          OutlinedButton(
            onPressed: onBack,
            style: OutlinedButton.styleFrom(
              foregroundColor: _ink,
              side: const BorderSide(color: gitLensBorder),
              backgroundColor: gitLensSurface.withValues(alpha: 0.6),
              minimumSize: const Size.fromHeight(50),
              padding: const EdgeInsets.symmetric(horizontal: 16),
              shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(16)),
              textStyle: const TextStyle(fontSize: 14, fontWeight: FontWeight.w700),
            ),
            child: const _ButtonContent(icon: Icons.insights_outlined, label: 'Back to Metrics'),
          ),
          const SizedBox(height: 14),
          const Text(
            'Made from your commit history in GitLens',
            textAlign: TextAlign.center,
            style: TextStyle(fontSize: 10.5, color: gitLensMuted),
          ),
        ],
      ),
    );
  }
}
