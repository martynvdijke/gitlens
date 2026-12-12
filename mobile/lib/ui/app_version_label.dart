import 'package:flutter/material.dart';
import 'package:package_info_plus/package_info_plus.dart';

/// A quiet, read-only line showing the installed app version.
///
/// The version comes from the built package itself (semantic-release rewrites
/// `pubspec.yaml` before the Android build), so it always matches the release
/// that was published. Nothing is drawn until the value is known, and nothing
/// is drawn if it cannot be read.
class AppVersionLabel extends StatefulWidget {
  const AppVersionLabel({
    super.key,
    this.padding = const EdgeInsets.only(top: 16, bottom: 8),
    this.textAlign = TextAlign.center,
  });

  final EdgeInsetsGeometry padding;
  final TextAlign textAlign;

  @override
  State<AppVersionLabel> createState() => _AppVersionLabelState();
}

class _AppVersionLabelState extends State<AppVersionLabel> {
  // Resolved once for the lifetime of the widget, not on every rebuild.
  late final Future<PackageInfo> _info = PackageInfo.fromPlatform();

  @override
  Widget build(BuildContext context) {
    return FutureBuilder<PackageInfo>(
      future: _info,
      builder: (context, snapshot) {
        final info = snapshot.data;
        if (snapshot.hasError || info == null || info.version.isEmpty) {
          return const SizedBox.shrink();
        }

        final label = 'Version ${info.version} (${info.buildNumber})';
        final theme = Theme.of(context);
        return Padding(
          padding: widget.padding,
          child: Semantics(
            // One clean announcement instead of reading the text twice.
            container: true,
            excludeSemantics: true,
            label: 'App $label',
            child: Text(
              label,
              textAlign: widget.textAlign,
              style: theme.textTheme.bodySmall
                  ?.copyWith(color: theme.colorScheme.onSurfaceVariant),
            ),
          ),
        );
      },
    );
  }
}
