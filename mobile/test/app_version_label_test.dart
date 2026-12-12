import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:gitlens/ui/app_version_label.dart';
import 'package:package_info_plus/package_info_plus.dart';

void main() {
  Widget host(Widget child) => MaterialApp(home: Scaffold(body: child));

  setUp(() {
    PackageInfo.setMockInitialValues(
      appName: 'GitLens',
      packageName: 'xyz.vandijke.gitlens',
      version: '1.48.6',
      buildNumber: '1',
      buildSignature: '',
    );
  });

  testWidgets('shows the version and build number from package info', (
    tester,
  ) async {
    await tester.pumpWidget(host(const AppVersionLabel()));
    await tester.pumpAndSettle();

    expect(find.text('Version 1.48.6 (1)'), findsOneWidget);

    final semantics = tester.getSemantics(find.text('Version 1.48.6 (1)'));
    expect(semantics.label, 'App Version 1.48.6 (1)');
  });

  testWidgets('renders nothing until the version is known', (tester) async {
    await tester.pumpWidget(host(const AppVersionLabel()));

    // First frame: the future has not resolved yet.
    expect(find.byType(Text), findsNothing);
    expect(find.byType(CircularProgressIndicator), findsNothing);

    await tester.pumpAndSettle();
    expect(find.text('Version 1.48.6 (1)'), findsOneWidget);
  });
}
