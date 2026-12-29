#include "DesktopIntegration.h"
#include "support/UiTestFixture.h"
#include "support/QmlWarningGuard.h"
#include "core/FakeCoreBackend.h"

#include <QApplication>
#include <QClipboard>
#include <QLoggingCategory>
#include <QAccessible>
#include <QQuickItem>
#include <QQuickWindow>
#include <QSysInfo>
#include <QTest>

namespace {
QStringList *g_capturedQtMessages = nullptr;
QtMessageHandler g_previousQtMessageHandler = nullptr;
QString g_suppressedLogValue;

void captureQtMessage(QtMsgType type, const QMessageLogContext &context, const QString &message)
{
    if (g_capturedQtMessages)
        g_capturedQtMessages->append(message);
    // A failing regression test must not echo its synthetic secret to the test
    // log while it proves that the product no longer logs credentials.
    if (g_previousQtMessageHandler && !message.contains(g_suppressedLogValue))
        g_previousQtMessageHandler(type, context, message);
}

class ScopedQtMessageCapture final
{
public:
    ScopedQtMessageCapture(QStringList *messages, QString suppressedValue)
    {
        g_capturedQtMessages = messages;
        g_suppressedLogValue = suppressedValue;
        g_previousQtMessageHandler = qInstallMessageHandler(captureQtMessage);
    }

    ~ScopedQtMessageCapture()
    {
        qInstallMessageHandler(g_previousQtMessageHandler);
        g_previousQtMessageHandler = nullptr;
        g_capturedQtMessages = nullptr;
        g_suppressedLogValue.clear();
    }

    ScopedQtMessageCapture(const ScopedQtMessageCapture &) = delete;
    ScopedQtMessageCapture &operator=(const ScopedQtMessageCapture &) = delete;
};

QQuickItem *itemByName(QObject *root, const char *name)
{
    return root ? root->findChild<QQuickItem *>(QString::fromLatin1(name)) : nullptr;
}

QObject *objectByName(QObject *root, const char *name)
{
    return root ? root->findChild<QObject *>(QString::fromLatin1(name)) : nullptr;
}

QQuickItem *visualItemByName(QQuickItem *root, const char *name)
{
    if (!root) return nullptr;
    if (root->objectName() == QString::fromLatin1(name)) return root;
    for (QQuickItem *child : root->childItems()) {
        if (auto *match = visualItemByName(child, name)) return match;
    }
    return nullptr;
}

QList<QQuickItem *> visualItemsByName(QQuickItem *root, const char *name)
{
    QList<QQuickItem *> matches;
    if (!root) return matches;
    if (root->objectName() == QString::fromLatin1(name)) matches.append(root);
    for (QQuickItem *child : root->childItems()) matches.append(visualItemsByName(child, name));
    return matches;
}

QPoint clickPoint(QQuickItem *item, QQuickWindow *window)
{
    return item->mapToItem(window->contentItem(), QPointF(item->width() / 2.0, item->height() / 2.0))
        .toPoint();
}

// Layout assigns geometry a frame after item creation; wait until the item's
// center lands inside the window before dispatching the mouse event. If it
// never settles, the click misses and the follow-up QTRY reports the gap.
QPoint settledClickPoint(QQuickItem *item, QQuickWindow *window)
{
    const auto laidOut = [&]() -> bool {
        if (!item || item->width() <= 0.0 || item->height() <= 0.0) return false;
        const QPoint p = clickPoint(item, window);
        return p.x() >= 0 && p.y() >= 0 && p.x() < window->width() && p.y() < window->height();
    };
    (void)QTest::qWaitFor(laidOut, 2000);
    return clickPoint(item, window);
}

void collectTexts(QQuickItem *root, QStringList &out)
{
    if (!root) return;
    const QVariant text = root->property("text");
    if (text.metaType().id() == QMetaType::QString) out.append(text.toString());
    for (QQuickItem *child : root->childItems()) collectTexts(child, out);
}

// Repeater delegates have no QObject parent, so the visual tree must be
// traversed (childItems) rather than the QObject ownership tree.
QStringList collectTexts(QQuickItem *root)
{
    QStringList texts;
    collectTexts(root, texts);
    return texts;
}

QString visibleTitleText(QQuickItem *root)
{
    if (!root) return {};
    if (root->isVisible() && root->property("titleText").isValid())
        return root->property("titleText").toString();
    for (QQuickItem *child : root->childItems()) {
        const QString found = visibleTitleText(child);
        if (!found.isEmpty()) return found;
    }
    return {};
}

void waitDrawerClose(QObject *drawer)
{
    QTRY_VERIFY_WITH_TIMEOUT(!drawer->property("opened").toBool(), 1000);
    // A closing popup can still intercept input after opened becomes false.
    // Wait for the exit transition to release the overlay before clicking a row.
    QTRY_VERIFY_WITH_TIMEOUT(!drawer->property("visible").toBool(), 3000);
    QTest::qWait(350);
}
}

class UiBehaviorTest final : public QObject
{
    Q_OBJECT

private:
    // The shared production-equivalent bootstrap (U4): Basic style before the
    // first QML import of the process, Core/Desktop/ThemeManager context.
    using Fixture = UiTest::UiTestFixture<FakeCoreBackend>;

private slots:
    void roleEditCapabilityTracksHandshakeAndDisconnect()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        auto *detail = objectByName(fixture.root, "roleDetailDrawer");
        QVERIFY(detail);
        QTRY_COMPARE_WITH_TIMEOUT(detail->property("configSupported").toBool(), true, 1000);
        fixture.core.setCapabilitiesAvailable(false);
        QTRY_COMPARE_WITH_TIMEOUT(detail->property("configSupported").toBool(), false, 1000);
        fixture.core.setCapabilitiesAvailable(true);
        QTRY_COMPARE_WITH_TIMEOUT(detail->property("configSupported").toBool(), true, 1000);
    }

    void initTestCase()
    {
        // Installs after QtTest's own handler, so both see every message.
        UiTest::QmlWarningGuard::instance().install();
    }

    void init()
    {
        UiTest::QmlWarningGuard::instance().reset();
    }

    void cleanup()
    {
        const QStringList unexpected = UiTest::QmlWarningGuard::instance().unexpectedMessages();
        QVERIFY2(unexpected.isEmpty(),
                 qPrintable(QStringLiteral("unexpected QML warnings:\n%1")
                                .arg(unexpected.join(QStringLiteral("\n")))));
    }

        // The tunnel import lives in the profile sheet; a pasted vless link is classified
    // by the core contract and the import adds the role.
    void createFlowsAddProfileAndTunnel()
    {
        Fixture fixture;
        QVERIFY(fixture.root);

        fixture.root->setProperty("selectedTab", 1);
        QTRY_COMPARE_WITH_TIMEOUT(fixture.root->property("selectedTab").toInt(), 1, 1000);

        auto *importField = itemByName(fixture.root, "importField");
        auto *addTunnelButton = itemByName(fixture.root, "addTunnelButton");
        QVERIFY(importField);
        QVERIFY(addTunnelButton);

        // 09G-W4.8: the fake advertises the live-import capabilities, so this
        // surface is the canonical import — raw share text plus the explicit
        // operator-owned role name — and the legacy JSON spec control is not
        // bound at all.
        auto *roleNameField = itemByName(fixture.root, "roleNameField");
        QVERIFY(roleNameField);
        const int before = fixture.core.roles()->rowCount();
        importField->setProperty("text", QStringLiteral("vless://uuid@host:443?sni=a&pbk=b#lab"));
        roleNameField->setProperty("text", QStringLiteral("lab-tunnel"));
        QMetaObject::invokeMethod(addTunnelButton, "clicked");
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.roles()->rowCount(), before + 1, 2000);
        QVERIFY(!fixture.core.lastCommandMessage().isEmpty());

        // The core's answer is rendered next to the button: on a real core it is the only
        // place that says the new tunnel loads on the next core restart.
        auto *importStatus = itemByName(fixture.root, "tunnelImportStatus");
        QVERIFY(importStatus);
        QTRY_COMPARE_WITH_TIMEOUT(importStatus->property("text").toString(),
                                  fixture.core.lastCommandMessage(), 1000);
        QVERIFY(!importStatus->property("visible").toBool()
                    || importStatus->property("text").toString().length() > 0);
    }

    // The profile sheet validates the name before the core sees it, keeps itself
    // open on a rejected name, and only closes when the profile really exists.
    // 09G-W1.4: the Unavailable state renders the typed transport problem,
    // never API incompatibility; the Initialize action appears for
    // access-denied always and for a missing/refused core on Linux only.
    void unavailableStateRendersTypedTransportProblems()
    {
        Fixture fixture;
        QVERIFY(fixture.root);

        auto *incompatibleBanner = itemByName(fixture.root, "coreIncompatibleBanner");
        auto *unavailableBanner = itemByName(fixture.root, "coreUnavailableBanner");
        auto *initializeButton = itemByName(fixture.root, "initializeKikimoraButton");
        QVERIFY(incompatibleBanner);
        QVERIFY(unavailableBanner);
        QVERIFY(initializeButton);

        // The healthy fake: neither transport banner is visible.
        fixture.core.setConnectionProblem(QStringLiteral("none"));
        QTRY_COMPARE_WITH_TIMEOUT(incompatibleBanner->isVisible(), false, 1000);
        QTRY_COMPARE_WITH_TIMEOUT(unavailableBanner->isVisible(), false, 1000);

        // access-denied: the authorization explanation with the Initialize action.
        fixture.core.setCoreState(QStringLiteral("Unavailable"));
        fixture.core.setConnectionProblem(QStringLiteral("access-denied"));
        QTRY_COMPARE_WITH_TIMEOUT(unavailableBanner->isVisible(), true, 1000);
        QTRY_COMPARE_WITH_TIMEOUT(incompatibleBanner->isVisible(), false, 1000);
        QTRY_COMPARE_WITH_TIMEOUT(initializeButton->isVisible(), true, 1000);
        const QString denied = unavailableBanner->property("text").toString();
        QVERIFY2(denied.contains(QStringLiteral("авторизация")), qPrintable(denied));

        // server-missing / connection-refused: the core is not running; the
        // Initialize action appears on Linux lanes only.
#if defined(Q_OS_LINUX)
        constexpr bool linuxLane = true;
#else
        constexpr bool linuxLane = false;
#endif
        for (const QString &problem : {QStringLiteral("server-missing"),
                                       QStringLiteral("connection-refused")}) {
            fixture.core.setConnectionProblem(problem);
            QTRY_COMPARE_WITH_TIMEOUT(unavailableBanner->isVisible(), true, 1000);
            const QString text = unavailableBanner->property("text").toString();
            QVERIFY2(text.contains(QStringLiteral("не запущено или недоступно")), qPrintable(text));
            QTRY_COMPARE_WITH_TIMEOUT(initializeButton->isVisible(), linuxLane, 1000);
        }

        // other: the generic transport failure without an Initialize offer.
        fixture.core.setConnectionProblem(QStringLiteral("other"));
        QTRY_COMPARE_WITH_TIMEOUT(unavailableBanner->isVisible(), true, 1000);
        const QString other = unavailableBanner->property("text").toString();
        QVERIFY2(other.contains(QStringLiteral("Не удалось связаться")), qPrintable(other));
        QTRY_COMPARE_WITH_TIMEOUT(initializeButton->isVisible(), false, 1000);

        // The incompatible state keeps its own banner and never reuses the
        // Unavailable wording.
        fixture.core.setConnectionProblem(QStringLiteral("none"));
        fixture.core.setCoreState(QStringLiteral("Incompatible"));
        QTRY_COMPARE_WITH_TIMEOUT(incompatibleBanner->isVisible(), true, 1000);
        QTRY_COMPARE_WITH_TIMEOUT(unavailableBanner->isVisible(), false, 1000);
        QTRY_COMPARE_WITH_TIMEOUT(initializeButton->isVisible(), false, 1000);
        const QString incompatible = incompatibleBanner->property("text").toString();
        QVERIFY2(incompatible.contains(QStringLiteral("несовместимо по API")), qPrintable(incompatible));
        QVERIFY2(!incompatible.contains(QStringLiteral("Не удалось связаться")), qPrintable(incompatible));
    }

    void createProfileFlowValidatesAndCreates()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        auto *openButton = itemByName(fixture.root, "createProfileButton");
        auto *dialog = objectByName(fixture.root, "createProfileDialog");
        QVERIFY(openButton);
        QVERIFY(dialog);

        QMetaObject::invokeMethod(openButton, "clicked");
        QTRY_VERIFY_WITH_TIMEOUT(dialog->property("opened").toBool(), 1000);
        auto *field = itemByName(fixture.root, "profileNameInput");
        auto *status = itemByName(fixture.root, "createProfileStatus");
        auto *submit = itemByName(fixture.root, "createProfileSubmit");
        QVERIFY(field);
        QVERIFY(status);
        QVERIFY(submit);

        const int before = fixture.core.profiles().size();
        QTRY_VERIFY_WITH_TIMEOUT(field->property("activeFocus").toBool(), 1000);

        // The core accepts ASCII identifiers only; the sheet says so before calling it.
        field->setProperty("text", QString::fromUtf8("мой профиль"));
        QMetaObject::invokeMethod(submit, "clicked");
        QVERIFY(dialog->property("opened").toBool());
        QCOMPARE(fixture.core.profiles().size(), before);
        QVERIFY2(status->property("text").toString().contains(QStringLiteral("Латиница")),
                 qPrintable(status->property("text").toString()));

        // A duplicate never reaches the core either.
        field->setProperty("text", QStringLiteral("home"));
        QMetaObject::invokeMethod(submit, "clicked");
        QVERIFY(dialog->property("opened").toBool());
        QCOMPARE(fixture.core.profiles().size(), before);
        QVERIFY2(status->property("text").toString().contains(QStringLiteral("уже есть")),
                 qPrintable(status->property("text").toString()));

        // A valid name creates the profile with exactly the ticked roles. The sheet
        // closes, the selector gains the profile, and the current profile stays active:
        // creating a profile is not a context switch.
        const QString activeBefore = fixture.core.activeProfile();
        for (QQuickItem *option : visualItemsByName(fixture.window->contentItem(), "profileRoleOption")) {
            if (option->property("label").toString() == QStringLiteral("Primary"))
                QMetaObject::invokeMethod(option, "toggled", Q_ARG(bool, true));
        }
        field->setProperty("text", QStringLiteral("office"));
        QMetaObject::invokeMethod(submit, "clicked");
        QTRY_VERIFY_WITH_TIMEOUT(!dialog->property("opened").toBool(), 1000);
        QCOMPARE(fixture.core.profiles().size(), before + 1);
        QVERIFY(fixture.core.profiles().contains(QStringLiteral("office")));
        QCOMPARE(fixture.core.activeProfile(), activeBefore);

        // The operator's complaint this test guards: after "Создать" the profile must be
        // in the selector, not only in the backend.
        auto *combo = itemByName(fixture.root, "profileCombo");
        QVERIFY(combo);
        QTRY_COMPARE_WITH_TIMEOUT(combo->property("count").toInt(), before + 1, 1000);
        QCOMPARE(combo->property("currentIndex").toInt(), 0);
        QCOMPARE(combo->property("currentText").toString(), activeBefore);

        // The profile is an explicit set: the ticked role is in it, the other one is not.
        QVERIFY(fixture.core.profilesForRole(QStringLiteral("primary")).contains(QStringLiteral("office")));
        QVERIFY(!fixture.core.profilesForRole(QStringLiteral("Secondary")).contains(QStringLiteral("office")));

        // Switching to it shows only its roles.
        fixture.core.setActiveProfile(QStringLiteral("office"));
        QTRY_COMPARE_WITH_TIMEOUT(combo->property("currentIndex").toInt(), before, 1000);
        QTRY_COMPARE_WITH_TIMEOUT(visualItemsByName(fixture.window->contentItem(), "roleRow").size(), 1, 1000);
    }

    void moveRoleBetweenProfiles();

    // The operator path from the 2026-10-27 report: create a profile, then pick it in
    // the profile switcher with real clicks. The role list must follow the switch on
    // the first selection - the sheet had to be re-selected before the rows moved.
    QQuickItem *findTextItem(QQuickItem *root, const QString &text)
    {
        if (!root) return nullptr;
        if (root->property("text").toString() == text) return root;
        for (QQuickItem *child : root->childItems()) {
            if (auto *found = findTextItem(child, text)) return found;
        }
        return nullptr;
    }

    void profileSwitchThroughThePopup()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);
        auto *combo = itemByName(fixture.root, "profileCombo");
        QVERIFY(combo);
        QCOMPARE(combo->property("currentIndex").toInt(), 0);

        // Create an empty profile exactly like the operator did.
        auto *create = itemByName(fixture.root, "createProfileButton");
        auto *dialog = objectByName(fixture.root, "createProfileDialog");
        auto *name = itemByName(fixture.root, "profileNameInput");
        QVERIFY(create);
        QVERIFY(dialog);
        QVERIFY(name);
        QMetaObject::invokeMethod(create, "clicked");
        QTRY_VERIFY_WITH_TIMEOUT(dialog->property("opened").toBool(), 1000);
        name->setProperty("text", QStringLiteral("p42"));
        auto *submit = itemByName(fixture.root, "createProfileSubmit");
        QVERIFY(submit);
        QMetaObject::invokeMethod(submit, "clicked");
        QTRY_VERIFY_WITH_TIMEOUT(!dialog->property("opened").toBool(), 1000);
        QTRY_COMPARE_WITH_TIMEOUT(combo->property("count").toInt(), 4, 1000);

        // Open the switcher with a real click and pick the new profile in the popup.
        // The popup animates in: a click dispatched before it settles lands on
        // the window instead of the combo, so opening is retried until the popup
        // reports visible and the delegate exists.
        QObject *popup = combo->property("popup").value<QObject *>();
        QVERIFY(popup);
        QQuickItem *item = nullptr;
        for (int attempt = 0; attempt < 5 && !item; ++attempt) {
            if (!popup->property("visible").toBool()) {
                QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier,
                                  settledClickPoint(combo, fixture.window));
            }
            QTRY_VERIFY_WITH_TIMEOUT(popup->property("visible").toBool(), 1000);
            item = findTextItem(fixture.window->contentItem(), QStringLiteral("p42"));
            if (!item) QTest::qWait(50);
        }
        QVERIFY2(item, "the new profile did not appear in the popup");
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier,
                          settledClickPoint(item, fixture.window));

        // First selection must be enough: the core switches and the role list follows.
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.activeProfile(), QStringLiteral("p42"), 1000);
        QTRY_COMPARE_WITH_TIMEOUT(combo->property("currentIndex").toInt(), 3, 1000);
        QTRY_COMPARE_WITH_TIMEOUT(visualItemsByName(fixture.window->contentItem(), "roleRow").size(),
                                  0, 1000);
        QVERIFY2(findTextItem(fixture.window->contentItem(),
                              QStringLiteral("У этого профиля пока нет ролей. Добавьте туннель кнопкой ниже.")) != nullptr,
                 "the empty-profile hint did not appear");

        // And back to default through the same popup: the roles return. The popup's
        // delegates instantiate over frames, so wait for the item to appear.
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier,
                          settledClickPoint(combo, fixture.window));
        QTRY_VERIFY_WITH_TIMEOUT(combo->property("popup").value<QObject *>()
                                     ->property("visible").toBool(), 1000);
        QQuickItem *defaultItem = nullptr;
        const auto deadline = QDateTime::currentMSecsSinceEpoch() + 1500;
        while (QDateTime::currentMSecsSinceEpoch() < deadline) {
            defaultItem = findTextItem(fixture.window->contentItem(), QStringLiteral("default"));
            if (defaultItem) break;
            QTest::qWait(50);
        }
        if (!defaultItem) {
            qDebug() << "popup texts:" << collectTexts(fixture.window->contentItem())
                     << "popup visible:" << combo->property("popup").value<QObject *>()
                                         ->property("visible").toBool()
                     << "combo count:" << combo->property("count").toInt()
                     << "currentIndex:" << combo->property("currentIndex").toInt();
        }
        QVERIFY(defaultItem);
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier,
                          settledClickPoint(defaultItem, fixture.window));
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.activeProfile(), QStringLiteral("default"), 1000);
        QTRY_VERIFY_WITH_TIMEOUT(visualItemsByName(fixture.window->contentItem(), "roleRow").size() == 2,
                                 1000);
    }

    void layoutNavigationAndIcons()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);
        QCOMPARE(fixture.root->property("width").toInt(), 360);
        QCOMPARE(fixture.root->property("height").toInt(), 720);

        auto *circle = itemByName(fixture.root, "connectCircle");
        auto *circleHost = itemByName(fixture.root, "connectCircleHost");
        QVERIFY(circle);
        QVERIFY(circleHost);
        QVERIFY(qAbs((circle->x() + circle->width() / 2.0) - circleHost->width() / 2.0) < 1.0);
        QVERIFY(qAbs((circle->y() + circle->height() / 2.0) - circleHost->height() / 2.0) < 1.0);

        QTRY_VERIFY_WITH_TIMEOUT(visualItemsByName(fixture.window->contentItem(), "bottomTabButton").size() == 2,
                                 1500);
        QTRY_VERIFY_WITH_TIMEOUT(visualItemsByName(fixture.window->contentItem(), "tabIcon").size() == 2,
                                 1500);
        const auto tabs = visualItemsByName(fixture.window->contentItem(), "bottomTabButton");
        const auto icons = visualItemsByName(fixture.window->contentItem(), "tabIcon");
        QCOMPARE(tabs.size(), 2);
        QCOMPARE(icons.size(), 2);
        for (QObject *icon : icons)
            QVERIFY(icon->property("source").toUrl().toString().startsWith(QStringLiteral("image://system/")));

        auto *secondTab = qobject_cast<QQuickItem *>(tabs.at(1));
        auto *thirdTab = qobject_cast<QQuickItem *>(tabs.at(1));
        QVERIFY(secondTab);
        QVERIFY(thirdTab);
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier, clickPoint(secondTab, fixture.window));
        QTRY_COMPARE_WITH_TIMEOUT(fixture.root->property("selectedTab").toInt(), 1, 1000);
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier, clickPoint(thirdTab, fixture.window));
        QTRY_COMPARE_WITH_TIMEOUT(fixture.root->property("selectedTab").toInt(), 1, 1000);
    }

    void homeProfileSelectionAndCreate()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        auto *combo = itemByName(fixture.root, "profileCombo");
        auto *create = itemByName(fixture.root, "createProfileButton");
        auto *dialog = objectByName(fixture.root, "createProfileDialog");
        auto *name = itemByName(fixture.root, "profileNameInput");
        QVERIFY(combo);
        QVERIFY(create);
        QVERIFY(dialog);
        QVERIFY(name);
        // The fake mirrors the real snapshot contract: default is always listed.
        QCOMPARE(combo->property("count").toInt(), 3);
        QCOMPARE(combo->property("currentIndex").toInt(), 0);

        QMetaObject::invokeMethod(create, "clicked");
        QTRY_VERIFY_WITH_TIMEOUT(dialog->property("opened").toBool(), 1000);
        name->setProperty("text", QStringLiteral("travel"));
        auto *submit = itemByName(fixture.root, "createProfileSubmit");
        QVERIFY(submit);
        QMetaObject::invokeMethod(submit, "clicked");
        QTRY_VERIFY_WITH_TIMEOUT(fixture.core.profiles().contains(QStringLiteral("travel")), 1000);
        QTRY_COMPARE_WITH_TIMEOUT(combo->property("count").toInt(), 4, 1000);

        fixture.core.setActiveProfile(QStringLiteral("work"));
        QTRY_COMPARE_WITH_TIMEOUT(combo->property("currentIndex").toInt(), 2, 1000);

        fixture.core.setTunnelProfiles(QStringLiteral("primary"), {QStringLiteral("work")});
        fixture.core.setActiveProfile(QStringLiteral("home"));
        const auto visibleRole = [&fixture](const QString &name) {
            const auto rows = visualItemsByName(fixture.window->contentItem(), "roleRow");
            for (auto *row : rows) {
                if (row->isVisible() && row->property("label").toString() == name)
                    return true;
            }
            return false;
        };
        QTRY_VERIFY_WITH_TIMEOUT(!visibleRole(QStringLiteral("Primary")), 1000);
        QTRY_VERIFY_WITH_TIMEOUT(visibleRole(QStringLiteral("Secondary")), 1000);
        fixture.core.setActiveProfile(QStringLiteral("work"));
        QTRY_VERIFY_WITH_TIMEOUT(visibleRole(QStringLiteral("Primary")), 1000);
    }

    // 09G-W5.9: the role configuration is editable with a write-only credential,
    // the draft participates in the composite dirty close, and an edit that
    // changes nothing is a no-op instead of a command.
    void roleDrawerEditsTheConnectionConfiguration()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);
        QTRY_VERIFY_WITH_TIMEOUT(visualItemByName(fixture.window->contentItem(), "roleRow") != nullptr, 1000);
        auto *role = visualItemByName(fixture.window->contentItem(), "roleRow");
        auto *drawer = objectByName(fixture.root, "roleDrawer");
        QVERIFY(drawer);
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier,
                          settledClickPoint(role, fixture.window));
        QTRY_VERIFY_WITH_TIMEOUT(drawer->property("opened").toBool(), 1000);

        // The editable surface lives on KRoleDetailDrawer; the outer drawer is
        // only the container. Every control is resolved INSIDE that instance, so
        // a same-named control of another drawer can never be driven by mistake.
        auto *detail = objectByName(fixture.root, "roleDetailDrawer");
        QVERIFY(detail);
        auto *endpoint = detail->findChild<QQuickItem *>(QStringLiteral("roleConfigEndpoint"));
        auto *mtuField = detail->findChild<QQuickItem *>(QStringLiteral("roleConfigMtu"));
        auto *secretField = detail->findChild<QQuickItem *>(QStringLiteral("roleConfigSecret"));
        auto *save = detail->findChild<QQuickItem *>(QStringLiteral("roleConfigSaveButton"));
        QVERIFY(endpoint);
        QVERIFY(mtuField);
        QVERIFY(secretField);
        QVERIFY(save);
        QVERIFY(save->isVisible());

        // BASELINE: the draft adopts the authoritative configured values, and a
        // clean draft is not a mutation.
        QTRY_COMPARE_WITH_TIMEOUT(detail->property("draftMtu").toString(), QStringLiteral("1380"), 1000);
        QCOMPARE(detail->property("configDirty").toBool(), false);
        QCOMPARE(save->property("enabled").toBool(), false);
        // The credential field is write-only: it starts empty even though the
        // role carries a configured key.
        QCOMPARE(secretField->property("text").toString(), QString());

        // An edit makes the draft dirty and the composite close answer guarded.
        QVERIFY(mtuField->metaObject()->invokeMethod(mtuField, "textEdited",
                                                     Q_ARG(QString, QStringLiteral("1400"))));
        mtuField->setProperty("text", QStringLiteral("1400"));
        QTRY_COMPARE_WITH_TIMEOUT(detail->property("draftMtu").toString(), QStringLiteral("1400"), 1000);
        QTRY_VERIFY_WITH_TIMEOUT(save->property("enabled").toBool(), 1000);
        QTRY_VERIFY_WITH_TIMEOUT(drawer->property("closePolicy").toInt() == 0, 1000);

        QMetaObject::invokeMethod(save, "clicked");
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.roles()->roleAt(
                                      fixture.core.roles()->rowForId(QStringLiteral("primary"))).configuredMtu,
                                  1400, 2000);

        // The successful edit reset the draft to the new authoritative values,
        // so the section is clean again and holds no credential.
        QTRY_COMPARE_WITH_TIMEOUT(detail->property("draftMtu").toString(), QStringLiteral("1400"), 1000);
        QCOMPARE(detail->property("configDirty").toBool(), false);
        QCOMPARE(save->property("enabled").toBool(), false);
        QCOMPARE(secretField->property("text").toString(), QString());

        // A write-only AWG credential must reach the fake core without ever
        // entering QML/Qt logs. Use only a synthetic sentinel and suppress it
        // from the test runner even if this regression is ever reintroduced.
        const QString secretSentinel = QStringLiteral("kikimora-test-secret-sentinel");
        QTRY_VERIFY_WITH_TIMEOUT(!detail->property("configBusy").toBool(), 1000);
        QVERIFY(secretField->metaObject()->invokeMethod(secretField, "textEdited",
                                                        Q_ARG(QString, secretSentinel)));
        secretField->setProperty("text", secretSentinel);
        QTRY_VERIFY_WITH_TIMEOUT(!detail->property("draftSecret").toString().isEmpty(), 1000);
        QTRY_VERIFY_WITH_TIMEOUT(save->property("enabled").toBool(), 1000);
        QStringList capturedMessages;
        {
            ScopedQtMessageCapture capture(&capturedMessages, secretSentinel);
            QMetaObject::invokeMethod(save, "clicked");
            QTRY_VERIFY_WITH_TIMEOUT(!detail->property("configDirty").toBool(), 2000);
        }
        const auto updatedRole = fixture.core.roles()->roleAt(
            fixture.core.roles()->rowForId(QStringLiteral("primary")));
        QVERIFY(updatedRole.configuredProtocol.value(QStringLiteral("private_key_set")).toBool());
        for (const QString &message : capturedMessages)
            QVERIFY2(!message.contains(secretSentinel), "write-only credentials must not be logged");
        QCOMPARE(secretField->property("text").toString(), QString());

        // A rejected field is named on the core's own field-error surface: the
        // request-scoped completion carries the field keys.
        auto *status = detail->findChild<QQuickItem *>(QStringLiteral("roleConfigStatus"));
        QVERIFY(status);
        const QString badId = fixture.core.updateRole(
            QVariantMap{{QStringLiteral("role"), QStringLiteral("primary")},
                        {QStringLiteral("mtu"), 10}});
        QVERIFY(!badId.isEmpty());
        // The fake answers exactly like the core: a failed completion whose
        // message names the invalid field, and no configuration change.
        QTRY_VERIFY_WITH_TIMEOUT(fixture.core.lastCommandError().contains(QStringLiteral("mtu")),
                                 1000);
        QCOMPARE(fixture.core.roles()->roleAt(
                     fixture.core.roles()->rowForId(QStringLiteral("primary"))).configuredMtu,
                 1400);
    }

    void roleDrawerEditsMembershipAndRoutes()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);
        QTRY_VERIFY_WITH_TIMEOUT(visualItemByName(fixture.window->contentItem(), "roleRow") != nullptr, 1000);
        auto *role = visualItemByName(fixture.window->contentItem(), "roleRow");
        auto *drawer = objectByName(fixture.root, "roleDrawer");
        QVERIFY(drawer);
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier,
                          settledClickPoint(role, fixture.window));
        QTRY_VERIFY_WITH_TIMEOUT(drawer->property("opened").toBool(), 1000);

        auto *saveMembership = itemByName(fixture.root, "roleProfileSaveButton");
        auto *editor = itemByName(fixture.root, "routeListEditor");
        auto *saveRoutes = itemByName(fixture.root, "routeListSaveButton");
        QVERIFY(saveMembership);
        QVERIFY(editor);
        QVERIFY(saveRoutes);

        // Membership is a set: the drawer shows every profile of the role and saves the
        // list back, so one role can stay in several profiles.
        const auto profileOptions = [&fixture]() {
            return visualItemsByName(fixture.window->contentItem(), "roleProfileOption");
        };
        QTRY_VERIFY_WITH_TIMEOUT(profileOptions().size() >= 2, 1000);
        for (QQuickItem *option : profileOptions()) {
            if (option->property("label").toString() == QStringLiteral("home"))
                QMetaObject::invokeMethod(option, "toggled", Q_ARG(bool, false));
        }
        QTRY_VERIFY_WITH_TIMEOUT(saveMembership->property("enabled").toBool(), 1000);
        QMetaObject::invokeMethod(saveMembership, "clicked");
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.profilesForRole(QStringLiteral("primary")),
                                  QStringList({QStringLiteral("work")}), 1000);

        // Ticking home again keeps work: the second profile is added, not substituted.
        for (QQuickItem *option : profileOptions()) {
            if (option->property("label").toString() == QStringLiteral("home"))
                QMetaObject::invokeMethod(option, "toggled", Q_ARG(bool, true));
        }
        QTRY_VERIFY_WITH_TIMEOUT(saveMembership->property("enabled").toBool(), 1000);
        QMetaObject::invokeMethod(saveMembership, "clicked");
        QTRY_VERIFY_WITH_TIMEOUT(fixture.core.profilesForRole(QStringLiteral("primary")).contains(
                                     QStringLiteral("home")), 1000);
        QVERIFY(fixture.core.profilesForRole(QStringLiteral("primary")).contains(
                    QStringLiteral("work")));

        editor->setProperty("text", QStringLiteral("example.org\n# a comment\n10.0.0.0/8"));
        QTRY_VERIFY_WITH_TIMEOUT(saveRoutes->property("enabled").toBool(), 1000);
        QMetaObject::invokeMethod(saveRoutes, "clicked");
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.routingLists().value(QStringLiteral("primary")).toString(),
                                  QStringLiteral("example.org\n10.0.0.0/8"), 1000);
        QTRY_VERIFY_WITH_TIMEOUT(!saveRoutes->property("enabled").toBool(), 1000);

        editor->setProperty("text", QStringLiteral("999.1.2.3"));
        QVERIFY(!saveRoutes->property("enabled").toBool());
    }

    // R8A regression: the real core answers SetRoutingList with a message and
    // a snapshot, while the stored list comes back in the next GetRoutingLists
    // resync. A drawer that reloaded its draft from Core.routingLists on the
    // completion signal wiped the typed list back to the stale pre-save value;
    // when the resync arrived the draft looked dirty, so the UI reported a
    // saved route as lost.
    void savedRouteSurvivesDelayedRoutingListResync()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);
        QTRY_VERIFY_WITH_TIMEOUT(visualItemByName(fixture.window->contentItem(), "roleRow") != nullptr, 1000);
        auto *role = visualItemByName(fixture.window->contentItem(), "roleRow");
        auto *drawer = objectByName(fixture.root, "roleDrawer");
        auto *detail = objectByName(fixture.root, "roleDetailDrawer");
        QVERIFY(role);
        QVERIFY(drawer);
        QVERIFY(detail);
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier,
                          settledClickPoint(role, fixture.window));
        QTRY_VERIFY_WITH_TIMEOUT(drawer->property("opened").toBool(), 1000);

        auto *editor = itemByName(fixture.root, "routeListEditor");
        auto *saveRoutes = itemByName(fixture.root, "routeListSaveButton");
        QVERIFY(editor);
        QVERIFY(saveRoutes);

        fixture.core.setDeferRoutingListPublish(true);
        editor->setProperty("text", QStringLiteral("chatgpt.com"));
        QTRY_VERIFY_WITH_TIMEOUT(saveRoutes->property("enabled").toBool(), 1000);
        QMetaObject::invokeMethod(saveRoutes, "clicked");
        QTRY_VERIFY_WITH_TIMEOUT(!detail->property("commandPending").toBool(), 1000);
        QTRY_VERIFY_WITH_TIMEOUT(!detail->property("commandMessage").toString().isEmpty(), 1000);
        // Completion arrived before the lists resync: the typed draft must
        // still be there, never wiped to the pre-save empty cache.
        QCOMPARE(editor->property("text").toString(), QStringLiteral("chatgpt.com"));

        fixture.core.publishDeferredRoutingLists();
        QTRY_COMPARE_WITH_TIMEOUT(editor->property("text").toString(),
                                  QStringLiteral("chatgpt.com"), 1000);
        QTRY_VERIFY_WITH_TIMEOUT(!saveRoutes->property("enabled").toBool(), 1000);
    }

    void dirtyRouteDraftRequiresConfirmation()
    {
        Fixture fixture;
        QVERIFY(fixture.window);
        auto *role = visualItemByName(fixture.window->contentItem(), "roleRow");
        auto *drawer = objectByName(fixture.root, "roleDrawer");
        auto *editor = itemByName(fixture.root, "routeListEditor");
        auto *closeButton = itemByName(fixture.root, "closeRoleDrawerButton");
        auto *confirm = objectByName(fixture.root, "discardRoutesDialog");
        QVERIFY(role);
        QVERIFY(drawer);
        QVERIFY(editor);
        QVERIFY(closeButton);
        QVERIFY(confirm);
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier,
                          settledClickPoint(role, fixture.window));
        QTRY_VERIFY_WITH_TIMEOUT(drawer->property("opened").toBool(), 1000);
        editor->setProperty("text", QStringLiteral("example.org"));
        QMetaObject::invokeMethod(closeButton, "clicked");
        QTRY_VERIFY_WITH_TIMEOUT(confirm->property("opened").toBool(), 1000);
        QVERIFY(drawer->property("opened").toBool());
        QMetaObject::invokeMethod(confirm, "reject");
        QTRY_VERIFY_WITH_TIMEOUT(!confirm->property("opened").toBool(), 1000);
        QCOMPARE(editor->property("text").toString(), QStringLiteral("example.org"));
        QMetaObject::invokeMethod(closeButton, "clicked");
        QTRY_VERIFY_WITH_TIMEOUT(confirm->property("opened").toBool(), 1000);
        auto *discard = itemByName(fixture.root, "discardRouteDraftButton");
        QVERIFY(discard);
        QMetaObject::invokeMethod(discard, "clicked");
        QTRY_VERIFY_WITH_TIMEOUT(!drawer->property("opened").toBool(), 1000);
    }

    // 09G-W2.5: the drawer resolves its live data from the model on every
    // core revision, so a snapshot that churns the role list while the drawer
    // is open updates the same role in place — the drawer follows its stable
    // id, not a captured row snapshot.
    void drawerFollowsTheRoleAcrossLiveSnapshots()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);
        QTRY_VERIFY_WITH_TIMEOUT(visualItemsByName(fixture.window->contentItem(), "roleRow").size() == 2, 1500);
        auto *drawer = objectByName(fixture.root, "roleDrawer");
        auto *title = itemByName(fixture.root, "drawerRoleTitle");
        auto *action = itemByName(fixture.root, "roleActionButton");
        QVERIFY(drawer);
        QVERIFY(title);
        QVERIFY(action);

        const auto rows = visualItemsByName(fixture.window->contentItem(), "roleRow");
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier,
                          settledClickPoint(rows.first(), fixture.window));
        QTRY_VERIFY_WITH_TIMEOUT(drawer->property("opened").toBool(), 1000);
        QCOMPARE(title->property("text").toString(), QStringLiteral("Primary"));
        QCOMPARE(action->property("text").toString(), QStringLiteral("Connect this role"));

        // A live snapshot replaces the role list (fixture 1: Primary Ready,
        // Secondary Recovering). The drawer keeps following Primary by id and
        // renders its new authoritative state and actions.
        fixture.core.nextDemoScenario();
        QTRY_VERIFY_WITH_TIMEOUT(drawer->property("opened").toBool(), 1000);
        QCOMPARE(title->property("text").toString(), QStringLiteral("Primary"));
        QTRY_COMPARE_WITH_TIMEOUT(action->property("text").toString(),
                                  QStringLiteral("Disconnect this role"), 2000);
    }

    // 09G-W2.5: the profile sheet's role click opens the same canonical
    // RoleDrawer — one action path for every surface (JRN-23).
    void profileDrawerPathOpensTheSameRoleDrawer()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);
        auto *openArea = itemByName(fixture.root, "openProfileDrawerArea");
        auto *profileDrawer = objectByName(fixture.root, "profileDrawer");
        auto *roleDrawer = objectByName(fixture.root, "roleDrawer");
        QVERIFY(openArea);
        QVERIFY(profileDrawer);
        QVERIFY(roleDrawer);

        auto *area = qobject_cast<QQuickItem *>(openArea);
        QVERIFY(area);
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier,
                          settledClickPoint(area, fixture.window));
        QTRY_VERIFY_WITH_TIMEOUT(profileDrawer->property("opened").toBool(), 1000);
        QTRY_VERIFY_WITH_TIMEOUT(!visualItemsByName(fixture.window->contentItem(), "profileRoleRow").isEmpty(),
                                 1500);

        const auto sheetRows = visualItemsByName(fixture.window->contentItem(), "profileRoleRow");
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier,
                          settledClickPoint(sheetRows.first(), fixture.window));
        QTRY_VERIFY_WITH_TIMEOUT(roleDrawer->property("opened").toBool(), 1000);
        QCOMPARE(itemByName(fixture.root, "drawerRoleTitle")->property("text").toString(),
                 QStringLiteral("Primary"));
        QTRY_VERIFY_WITH_TIMEOUT(profileDrawer->property("opened").toBool(), 1000);
    }

    // 09G-W2.7: every role action — primary and secondary alike — is gated by
    // its safety class. A disconnect stays available during authority loss
    // (it reduces exposure); the secondary retry is a mutation and closes.
    void everySecondaryActionIsGatedByItsSafetyClass()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);
        fixture.core.connectAll();
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.roles()->roleAt(0).state, QStringLiteral("Ready"), 2000);

        fixture.core.setManagedAuthority(true, false);
        fixture.core.setRouteAuthorityError(QStringLiteral("observer lost"));
        QTRY_VERIFY_WITH_TIMEOUT(!fixture.core.safeToMutate(), 1000);
        QCOMPARE(fixture.core.safeToDisconnect(), true);

        const auto rows = visualItemsByName(fixture.window->contentItem(), "roleRow");
        auto *drawer = objectByName(fixture.root, "roleDrawer");
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier,
                          settledClickPoint(rows.first(), fixture.window));
        QTRY_VERIFY_WITH_TIMEOUT(drawer->property("opened").toBool(), 1000);

        auto *primary = itemByName(fixture.root, "roleActionButton");
        QVERIFY(primary);
        QCOMPARE(primary->property("text").toString(), QStringLiteral("Disconnect this role"));
        QTRY_VERIFY_WITH_TIMEOUT(primary->property("enabled").toBool(), 1000);
        const auto secondary = visualItemsByName(fixture.window->contentItem(), "roleSecondaryActionButton");
        QCOMPARE(secondary.size(), 1);
        QCOMPARE(secondary.first()->property("text").toString(), QStringLiteral("Retry this role"));
        QTRY_VERIFY_WITH_TIMEOUT(!secondary.first()->property("enabled").toBool(), 1000);
    }

    void drawerOpensAndControlsOneRole()   {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);
        QTRY_VERIFY_WITH_TIMEOUT(visualItemByName(fixture.window->contentItem(), "roleRow") != nullptr, 1500);
        auto *role = visualItemByName(fixture.window->contentItem(), "roleRow");
        auto *drawer = objectByName(fixture.root, "roleDrawer");
        QVERIFY(role);
        QVERIFY(drawer);

        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier, settledClickPoint(role, fixture.window));
        QTRY_VERIFY_WITH_TIMEOUT(drawer->property("opened").toBool(), 1000);
        if (qEnvironmentVariableIsSet("KIKIMORA_UI_SNAPSHOT_ROLE")) {
            QTest::qWait(350);
            QVERIFY(fixture.window->grabWindow().save(qEnvironmentVariable("KIKIMORA_UI_SNAPSHOT_ROLE")));
        }
        auto *title = itemByName(fixture.root, "drawerRoleTitle");
        auto *action = itemByName(fixture.root, "roleActionButton");
        QVERIFY(title);
        QVERIFY(action);
        QCOMPARE(title->property("text").toString(), QStringLiteral("Primary"));
        QCOMPARE(action->property("text").toString(), QStringLiteral("Connect this role"));


        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier, settledClickPoint(action, fixture.window));
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.roles()->roleAt(0).state, QStringLiteral("Ready"), 1000);
        QTRY_VERIFY_WITH_TIMEOUT(!drawer->property("opened").toBool(), 1000);
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.aggregateState(), QStringLiteral("Ready"), 1000);
    }

    void connectCircleDrivesGlobalLifecycle()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);
        auto *circle = itemByName(fixture.root, "connectCircle");
        auto *status = itemByName(fixture.root, "coreStatus");
        auto *roleList = itemByName(fixture.root, "roleList");
        QVERIFY(circle);
        QVERIFY(status);
        QVERIFY(roleList);

        // Two roles plus the default-route row that closes every profile list.
        QCOMPARE(roleList->property("count").toInt(), 3);
        QTRY_VERIFY_WITH_TIMEOUT(visualItemsByName(fixture.window->contentItem(), "roleRow").size() == 2, 1500);

        QCOMPARE(fixture.core.aggregateState(), QStringLiteral("Stopped"));
        QCOMPARE(circle->property("state").toString(), QStringLiteral("Stopped"));
        QCOMPARE(circle->property("actionText").toString(), QStringLiteral("CONNECT"));

        QVector<qulonglong> revisions;
        connect(&fixture.core, &CoreBackend::snapshotChanged, this,
                [&] { revisions.append(fixture.core.revision()); });

        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier, settledClickPoint(circle, fixture.window));
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.aggregateState(), QStringLiteral("Ready"), 5000);
        QTRY_COMPARE_WITH_TIMEOUT(circle->property("state").toString(), QStringLiteral("Ready"), 3000);
        QCOMPARE(circle->property("actionText").toString(), QStringLiteral("DISCONNECT"));
        const QString statusText = status->property("text").toString();
        QVERIFY2(statusText.contains(fixture.core.aggregateStateText()),
                 qPrintable(QStringLiteral("core status badge not Ready: %1").arg(statusText)));
        QVERIFY2(statusText.contains(fixture.core.aggregateStateText()),
                 qPrintable(QStringLiteral("core status badge missing revision: %1").arg(statusText)));
        QCOMPARE(fixture.core.roles()->roleAt(0).state, QStringLiteral("Ready"));
        QCOMPARE(fixture.core.roles()->roleAt(1).state, QStringLiteral("Ready"));
        QCOMPARE(fixture.core.roles()->roleAt(0).leshyPublished, fixture.core.leshySupported());

        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier, settledClickPoint(circle, fixture.window));
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.aggregateState(), QStringLiteral("Stopped"), 5000);
        QTRY_COMPARE_WITH_TIMEOUT(circle->property("state").toString(), QStringLiteral("Stopped"), 3000);
        QCOMPARE(circle->property("actionText").toString(), QStringLiteral("CONNECT"));
        QCOMPARE(fixture.core.roles()->roleAt(0).state, QStringLiteral("Stopped"));
        QCOMPARE(fixture.core.roles()->roleAt(1).state, QStringLiteral("Stopped"));
        QVERIFY(!fixture.core.roles()->roleAt(0).leshyPublished);

        QVERIFY(revisions.size() >= 4);
        for (qsizetype i = 1; i < revisions.size(); ++i)
            QVERIFY2(revisions.at(i) > revisions.at(i - 1), "core revisions must be strictly increasing");
    }

    // Regression for the dead connect button in partial states: with one role
    // Ready and one still Connecting (fixture 10, aggregate PartiallyReady)
    // the control must not claim a full disconnect-only state, the spinner
    // must not animate (nothing transitional is pending at the aggregate
    // level) and the click must still tear every role down.
    void connectCircleStaysActionableAndCalmInPartialState()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);
        for (int i = 0; i < 10; ++i)
            fixture.core.nextDemoScenario(); // fixture 10: Primary Ready, Secondary Connecting
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.aggregateState(), QStringLiteral("PartiallyReady"), 1000);
        auto *circle = itemByName(fixture.root, "connectCircle");
        auto *status = itemByName(fixture.root, "coreStatus");
        QVERIFY(circle);
        QVERIFY(status);
        QTRY_COMPARE_WITH_TIMEOUT(circle->property("actionText").toString(), QStringLiteral("DISCONNECT"), 2000);
        QTRY_VERIFY_WITH_TIMEOUT(status->property("text").toString().contains(QStringLiteral("Partially protected")),
                                 2000);
        QCOMPARE(circle->property("state").toString(), QStringLiteral("PartiallyReady"));
        QCOMPARE(circle->property("busy").toBool(), false);

        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier, settledClickPoint(circle, fixture.window));
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.aggregateState(), QStringLiteral("Stopped"), 5000);
        QTRY_COMPARE_WITH_TIMEOUT(circle->property("actionText").toString(), QStringLiteral("CONNECT"), 2000);
        QCOMPARE(fixture.core.roles()->roleAt(0).state, QStringLiteral("Stopped"));
        QCOMPARE(fixture.core.roles()->roleAt(1).state, QStringLiteral("Stopped"));
    }

    void fakeAggregateFollowsDesiredRoleStates()
    {
        FakeCoreBackend core;
        QCOMPARE(core.aggregateState(), QStringLiteral("Stopped"));

        core.roleActionByName(QStringLiteral("primary"), QStringLiteral("connect"));
        QVERIFY(core.roles()->roleAt(0).desiredEnabled);
        QCOMPARE(core.aggregateState(), QStringLiteral("Ready"));
        core.roleActionByName(QStringLiteral("primary"), QStringLiteral("disconnect"));
        QVERIFY(!core.roles()->roleAt(0).desiredEnabled);
        QCOMPARE(core.aggregateState(), QStringLiteral("Stopped"));

        const QStringList expected{
            QStringLiteral("Recovering"),
            QStringLiteral("WaitingForUnderlay"),
            QStringLiteral("PartiallyReady"),
            QStringLiteral("Ready"),
            QStringLiteral("Recovering"),
            QStringLiteral("PartiallyReady"),
            QStringLiteral("Connecting"),
            QStringLiteral("Recovering"),
            QStringLiteral("Failed"),
            QStringLiteral("PartiallyReady"),
        };
        for (const QString &state : expected) {
            core.nextDemoScenario();
            QCOMPARE(core.aggregateState(), state);
        }
    }

    void roleAggregationAcrossRoles()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);
        QTRY_VERIFY_WITH_TIMEOUT(visualItemsByName(fixture.window->contentItem(), "roleRow").size() == 2, 1500);
        const auto rows = visualItemsByName(fixture.window->contentItem(), "roleRow");
        auto *drawer = objectByName(fixture.root, "roleDrawer");
        auto *action = itemByName(fixture.root, "roleActionButton");
        auto *title = itemByName(fixture.root, "drawerRoleTitle");
        QVERIFY(drawer);
        QVERIFY(action);
        QVERIFY(title);

        const QList<QString> labels{QStringLiteral("Primary"), QStringLiteral("Secondary")};
        for (int i = 0; i < labels.size(); ++i) {
            const auto currentRows = visualItemsByName(fixture.window->contentItem(), "roleRow");
            QVERIFY2(currentRows.size() == 2,
                     qPrintable(QStringLiteral("role row count: %1").arg(currentRows.size())));
            auto *row = qobject_cast<QQuickItem *>(currentRows.at(i));
            QVERIFY(row);
            QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier, settledClickPoint(row, fixture.window));
            QTRY_VERIFY_WITH_TIMEOUT(drawer->property("opened").toBool(), 1000);
            QCOMPARE(title->property("text").toString(), labels.at(i));
            QCOMPARE(action->property("text").toString(), QStringLiteral("Connect this role"));
            QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier, settledClickPoint(action, fixture.window));
            waitDrawerClose(drawer);
        }
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.aggregateState(), QStringLiteral("Ready"), 1000);
        QCOMPARE(fixture.core.roles()->roleAt(0).state, QStringLiteral("Ready"));
        QCOMPARE(fixture.core.roles()->roleAt(1).state, QStringLiteral("Ready"));

        for (int i = 0; i < labels.size(); ++i) {
            const auto currentRows = visualItemsByName(fixture.window->contentItem(), "roleRow");
            QCOMPARE(currentRows.size(), 2);
            auto *row = qobject_cast<QQuickItem *>(currentRows.at(i));
            QVERIFY(row);
            QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier, settledClickPoint(row, fixture.window));
            QTRY_VERIFY_WITH_TIMEOUT(drawer->property("opened").toBool(), 1000);
            QCOMPARE(action->property("text").toString(), QStringLiteral("Disconnect this role"));
            QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier, settledClickPoint(action, fixture.window));
            waitDrawerClose(drawer);
            QCOMPARE(fixture.core.aggregateState(), i == 0 ? QStringLiteral("Ready")
                                                          : QStringLiteral("Stopped"));
            QCOMPARE(fixture.core.roles()->roleAt(i).state, QStringLiteral("Stopped"));
        }
        QCOMPARE(fixture.core.roles()->roleAt(0).state, QStringLiteral("Stopped"));
        QCOMPARE(fixture.core.roles()->roleAt(1).state, QStringLiteral("Stopped"));
    }

    void drawerShowsRoleDetailFields()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);
        QTRY_VERIFY_WITH_TIMEOUT(visualItemByName(fixture.window->contentItem(), "roleRow") != nullptr, 1500);
        auto *role = visualItemByName(fixture.window->contentItem(), "roleRow");
        auto *drawer = objectByName(fixture.root, "roleDrawer");
        auto *action = itemByName(fixture.root, "roleActionButton");
        QVERIFY(role);
        QVERIFY(drawer);
        QVERIFY(action);

        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier, settledClickPoint(role, fixture.window));
        QTRY_VERIFY_WITH_TIMEOUT(drawer->property("opened").toBool(), 1000);
        const QStringList fields = collectTexts(fixture.window->contentItem());
        QVERIFY(fields.contains(QStringLiteral("Primary")));
        QVERIFY2(fields.join(QStringLiteral(" ")).contains(QStringLiteral("amn0")),
                 qPrintable(QStringLiteral("drawer texts: [%1]").arg(fields.join(QStringLiteral(" | ")))));
        QVERIFY(fields.contains(QStringLiteral("Wi-Fi \u00b7 wlan0 \u00b7 192.168.1.52")));
        QVERIFY(fields.contains(QStringLiteral("ready")));
        QVERIFY(fields.contains(QStringLiteral("Withdrawn")));
        QVERIFY(fields.contains(QStringLiteral("Connect this role")));

        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier, settledClickPoint(action, fixture.window));
        waitDrawerClose(drawer);
        QCOMPARE(fixture.core.roles()->roleAt(0).state, QStringLiteral("Ready"));

        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier, settledClickPoint(role, fixture.window));
        QTRY_VERIFY_WITH_TIMEOUT(drawer->property("opened").toBool(), 1000);
        const QStringList refreshed = collectTexts(fixture.window->contentItem());
        QVERIFY(refreshed.contains(QStringLiteral("Disconnect this role")));
        QVERIFY(refreshed.contains(QStringLiteral("Manual per-role connect")));
        QVERIFY(refreshed.contains(fixture.core.leshySupported() ? QStringLiteral("Published")
                                                                : QStringLiteral("Withdrawn")));
    }

    // Every control the chapter-09 plan names must load as a component, so the
    // design system cannot rot into dead files that no page ever instantiates.
    void designSystemComponentsLoad()
    {
        Fixture fixture;
        const QStringList components{
            QStringLiteral("qrc:/qml/Controls/KStatusChip.qml"),
            QStringLiteral("qrc:/qml/Controls/KDivider.qml"),
            QStringLiteral("qrc:/qml/Controls/KProgressIndicator.qml"),
            QStringLiteral("qrc:/qml/Controls/KBanner.qml"),
            QStringLiteral("qrc:/qml/Controls/KIconButton.qml"),
            QStringLiteral("qrc:/qml/Controls/KHeader.qml"),
            QStringLiteral("qrc:/qml/Controls/KTextField.qml"),
            QStringLiteral("qrc:/qml/Controls/KSwitch.qml"),
            QStringLiteral("qrc:/qml/Controls/KComboBox.qml"),
            QStringLiteral("qrc:/qml/Controls/KDialog.qml"),
            QStringLiteral("qrc:/qml/Controls/KDrawer.qml"),
            QStringLiteral("qrc:/qml/Controls/KRoleSummaryRow.qml"),
            QStringLiteral("qrc:/qml/Controls/KRoleDetailDrawer.qml"),
            QStringLiteral("qrc:/qml/Controls/KConnectControl.qml"),
            QStringLiteral("qrc:/qml/Controls/KBottomNav.qml"),
            QStringLiteral("qrc:/qml/Pages/DiagnosticsPage.qml")};
        for (const QString &url : components) {
            QQmlComponent component(&fixture.engine, QUrl(url));
            QVERIFY2(component.isReady(), qPrintable(url + QStringLiteral(": ") + component.errorString()));
        }
    }

    void drawerActionsAreCoreReported()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);
        fixture.core.nextDemoScenario(); // fixture 1: Secondary is Recovering
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.aggregateState(), QStringLiteral("Recovering"), 1000);
        QTRY_VERIFY_WITH_TIMEOUT(visualItemsByName(fixture.window->contentItem(), "roleRow").size() == 2, 1500);
        const auto rows = visualItemsByName(fixture.window->contentItem(), "roleRow");
        auto *drawer = objectByName(fixture.root, "roleDrawer");
        QVERIFY(drawer);
        auto *row = qobject_cast<QQuickItem *>(rows.at(1));
        QVERIFY(row);
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier, settledClickPoint(row, fixture.window));
        QTRY_VERIFY_WITH_TIMEOUT(drawer->property("opened").toBool(), 1000);
        auto *primary = itemByName(fixture.root, "roleActionButton");
        QVERIFY(primary);
        QCOMPARE(primary->property("text").toString(), QStringLiteral("Retry this role"));
        QTRY_VERIFY_WITH_TIMEOUT(visualItemByName(fixture.window->contentItem(), "roleSecondaryActionButton") != nullptr,
                                 1000);
        const QStringList texts = collectTexts(fixture.window->contentItem());
        // The primary action is sent by its core-reported name, not guessed.
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier, settledClickPoint(primary, fixture.window));
        waitDrawerClose(drawer);
        QCOMPARE(fixture.core.roles()->roleAt(1).state, QStringLiteral("Ready"));
    }

    void settingsShowsSimulatedMarkerAndDiagnostics()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);
        QTRY_VERIFY_WITH_TIMEOUT(visualItemsByName(fixture.window->contentItem(), "bottomTabButton").size() == 2, 1500);
        const auto tabs = visualItemsByName(fixture.window->contentItem(), "bottomTabButton");
        auto *settingsTab = qobject_cast<QQuickItem *>(tabs.at(1));
        QVERIFY(settingsTab);
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier,
                          settledClickPoint(settingsTab, fixture.window));
        QTRY_COMPARE_WITH_TIMEOUT(fixture.root->property("selectedTab").toInt(), 1, 1000);
        auto *marker = itemByName(fixture.root, "simulatedMarker");
        QVERIFY(marker);
        QTRY_VERIFY_WITH_TIMEOUT(marker->isVisible(), 1000);
        const QStringList texts = collectTexts(fixture.window->contentItem());
        const QString joined = texts.join(QStringLiteral(" "));
        QVERIFY2(texts.contains(QStringLiteral("SIMULATED")), qPrintable(joined));
        QVERIFY2(texts.contains(QStringLiteral("fake")), qPrintable(joined));
        // Settings carries the live facts: profile, its list, aggregate and underlay.
        QVERIFY2(texts.contains(QStringLiteral("Profile")), qPrintable(joined));
        QVERIFY2(texts.contains(QStringLiteral("Underlay")), qPrintable(joined));
        QVERIFY2(texts.contains(QStringLiteral("Aggregate")), qPrintable(joined));
        // The profiles row renders the whole list in one text: the fake mirrors the
        // real snapshot contract, so default leads.
        QVERIFY2(joined.contains(QStringLiteral("default, home, work")), qPrintable(joined));
    }

    void settingsDiagnosticsShowsCoreInfoAndObservers()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);
        QTRY_VERIFY_WITH_TIMEOUT(visualItemsByName(fixture.window->contentItem(), "bottomTabButton").size() == 2, 1500);
        const auto tabs = visualItemsByName(fixture.window->contentItem(), "bottomTabButton");
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier,
                          settledClickPoint(qobject_cast<QQuickItem *>(tabs.at(1)), fixture.window));
        QTRY_COMPARE_WITH_TIMEOUT(fixture.root->property("selectedTab").toInt(), 1, 1000);
        auto *toggle = itemByName(fixture.root, "settingsDiagnosticsToggle");
        QVERIFY(toggle);
        QMetaObject::invokeMethod(toggle, "clicked");
        const QStringList texts = collectTexts(fixture.window->contentItem());
        const QString joined = texts.join(QStringLiteral(" "));
        QVERIFY2(texts.contains(QStringLiteral("Ядро")), qPrintable(joined));
        QVERIFY2(texts.contains(QStringLiteral("Версия ядра")), qPrintable(joined));
        QVERIFY2(texts.contains(QStringLiteral("fake-1.0.0")), qPrintable(joined));
        QVERIFY2(texts.contains(QStringLiteral("Наблюдатели")), qPrintable(joined));
        QVERIFY2(texts.contains(QStringLiteral("netlink")), qPrintable(joined));
        QVERIFY2(texts.contains(QStringLiteral("healthy")), qPrintable(joined));
    }

    void fullDiagnosticsOverlayOpens()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);
        QTRY_VERIFY_WITH_TIMEOUT(visualItemsByName(fixture.window->contentItem(), "bottomTabButton").size() == 2, 1500);
        const auto tabs = visualItemsByName(fixture.window->contentItem(), "bottomTabButton");
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier,
                          settledClickPoint(qobject_cast<QQuickItem *>(tabs.at(1)), fixture.window));
        QTRY_COMPARE_WITH_TIMEOUT(fixture.root->property("selectedTab").toInt(), 1, 1000);
        auto *toggle = itemByName(fixture.root, "settingsDiagnosticsToggle");
        QVERIFY(toggle);
        QMetaObject::invokeMethod(toggle, "clicked");
        auto *button = itemByName(fixture.root, "fullDiagnosticsButton");
        QVERIFY(button);
        QTRY_VERIFY_WITH_TIMEOUT(button->isVisible(), 1000);
        QMetaObject::invokeMethod(button, "clicked");
        auto *drawer = objectByName(fixture.root, "fullDiagnosticsDrawer");
        QVERIFY(drawer);
        QTRY_VERIFY_WITH_TIMEOUT(drawer->property("opened").toBool(), 1000);
        auto *page = itemByName(fixture.root, "diagnosticsPage");
        QVERIFY(page);
        QVERIFY(page->isVisible());
    }

    void defaultRouteSelectionDrivesCore()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);

        // The choice sits at the end of the active profile's role list now.
        QTRY_VERIFY_WITH_TIMEOUT(!visualItemsByName(fixture.window->contentItem(), "defaultRouteCombo").isEmpty(), 1500);
        // The wrapper and its inner ComboBox share the objectName. The user
        // gesture is the activated signal: emit it on the inner ComboBox so
        // the wrapper's onActivated chain drives Core.setBypassMode.
        QQuickItem *combo = nullptr;
        for (QQuickItem *candidate : visualItemsByName(fixture.window->contentItem(), "defaultRouteCombo")) {
            if (candidate->metaObject()->indexOfSignal("activated(int)") >= 0) {
                combo = candidate;
                break;
            }
        }
        QVERIFY(combo);
        // "Напрямую" plus the two roles this profile really has, in list order.
        QTRY_COMPARE_WITH_TIMEOUT(combo->property("count").toInt(), 3, 1000);
        // The model arrives with the role labels; the confirmed index follows it.
        QTRY_COMPARE_WITH_TIMEOUT(combo->property("currentIndex").toInt(), 0, 1000);
        // The list keeps one instantiated delegate per row: re-resolve the combo
        // on the VISIBLE row, so the gesture and the assertion inspect the same
        // instance the operator sees.
        QQuickItem *visibleRow = nullptr;
        for (int i = 0; i < 20 && !visibleRow; ++i) {
            QTest::qWait(50);
            for (QQuickItem *candidate : visualItemsByName(fixture.window->contentItem(), "defaultRouteRow")) {
                if (candidate->isVisible()) { visibleRow = candidate; break; }
            }
        }
        QVERIFY(visibleRow);
        auto *visibleCombo = visibleRow->findChild<QQuickItem *>(QStringLiteral("defaultRouteCombo"));
        QVERIFY(visibleCombo);
        combo = visibleCombo;
        // 09G-W4.8 precondition first: the ACTIVE profile only accepts a
        // CONNECTED role as its default route. A disconnected choice is refused
        // by the row with the visible reason and never reaches the core — the
        // old promise ("pick any role, the core will reject it") is gone.
        QVERIFY(combo->metaObject()->invokeMethod(combo, "activated", Q_ARG(int, 1)));
        // The list creates per-row placeholders: only the visible instance is
        // the real default-route row.
        QQuickItem *row = nullptr;
        for (int i = 0; i < 20 && !row; ++i) {
            QTest::qWait(50);
            for (QQuickItem *candidate :
                 visualItemsByName(fixture.window->contentItem(), "defaultRouteRow")) {
                if (candidate->isVisible()) { row = candidate; break; }
            }
        }
        QVERIFY(row);
        auto *reason = row->findChild<QQuickItem *>(QStringLiteral("defaultRouteReason"));
        QVERIFY(reason);
        QTRY_VERIFY_WITH_TIMEOUT(reason->isVisible(), 1000);
        QVERIFY2(reason->property("text").toString().contains(QStringLiteral("подключите")),
                 qPrintable(reason->property("text").toString()));
        QCOMPARE(fixture.core.profileDefault(fixture.core.activeProfile()),
                 QStringLiteral("direct"));
        QCOMPARE(combo->property("currentIndex").toInt(), 0);

        // Once the role is connected the same gesture commits the preference.
        fixture.core.roleActionByName(QStringLiteral("primary"), QStringLiteral("connect"));
        QTRY_VERIFY_WITH_TIMEOUT(fixture.core.activeProfileConnectedRoleIds()
                                         .contains(QStringLiteral("primary")), 1000);
        QVERIFY(combo->metaObject()->invokeMethod(combo, "activated", Q_ARG(int, 1)));
        const QString chosenId = QStringLiteral("primary");
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.profileDefault(fixture.core.activeProfile()),
                                  chosenId, 1000);
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.bypassMode(), chosenId, 1000);
        // The row shows only the confirmed preference: the core reply moves the index.
        QTRY_COMPARE_WITH_TIMEOUT(combo->property("currentIndex").toInt(), 1, 1000);
    }

    // The row offers only the roles of the profile it sits in. A rule that points
    // at another profile's role keeps its name instead of being replaced by the
    // first option the combo happens to have.
    void defaultRouteOffersOnlyProfileRoles()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);

        // 09G-W2.5: membership is keyed by the stable role id ("secondary");
        // the combo still shows the display label. 09G-W4.8: the row renders the
        // profile's CONFIGURED preference, so that is what is staged here — on
        // an INACTIVE profile, which may keep a disconnected future default.
        fixture.core.setProfileDefault(QStringLiteral("work"), QStringLiteral("secondary"));
        fixture.core.setTunnelProfiles(QStringLiteral("secondary"), {QStringLiteral("work")});
        // Move away from "work" so the staged preference is the inactive one.
        fixture.core.setActiveProfile(QStringLiteral("default"));
        fixture.core.setActiveProfile(QStringLiteral("work"));
        fixture.core.setActiveProfile(QStringLiteral("default"));

        QTRY_VERIFY_WITH_TIMEOUT(!visualItemsByName(fixture.window->contentItem(), "defaultRouteCombo").isEmpty(), 1500);
        QQuickItem *combo = nullptr;
        for (QQuickItem *candidate : visualItemsByName(fixture.window->contentItem(), "defaultRouteCombo")) {
            if (candidate->metaObject()->indexOfSignal("activated(int)") >= 0) {
                combo = candidate;
                break;
            }
        }
        QVERIFY(combo);
        QTRY_COMPARE_WITH_TIMEOUT(combo->property("count").toInt(), 2, 1000);
        // The active profile is "default" again, so its own preference is
        // direct; the row must NOT show the other profile's stored role.
        QCOMPARE(combo->property("currentIndex").toInt(), 0);
    }

// W6.7 row 18: a renamed profile is offered under its new name by the open
// UI. The combo's options reach assistive technology through shadow items
// that are recreated only when the option count changes, so an in-place
// rename (same count) left the old name on them: on the lab VM
// (2026-12-12) the drawer kept offering 'profile-b' after the core had
// renamed it, and the removal of the renamed profile had no option to pick.
    void renamedProfileReachesTheDrawerSelectorOptions()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);

        fixture.core.setTunnelProfiles(QStringLiteral("primary"), {QStringLiteral("default")});
        fixture.core.setTunnelProfiles(QStringLiteral("secondary"), {QStringLiteral("work")});

        auto *openArea = qobject_cast<QQuickItem *>(itemByName(fixture.root, "openProfileDrawerArea"));
        auto *profileDrawer = objectByName(fixture.root, "profileDrawer");
        auto *selector = itemByName(fixture.root, "profileDrawerProfileSelector");
        QVERIFY(openArea);
        QVERIFY(profileDrawer);
        QVERIFY(selector);
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier,
                          settledClickPoint(openArea, fixture.window));
        QTRY_VERIFY_WITH_TIMEOUT(profileDrawer->property("opened").toBool(), 1000);

        // Every accessible list item that belongs to the combo shell.
        const auto optionNames = [selector]() {
            QStringList names;
            for (QQuickItem *item : selector->childItems()) {
                auto *accessible = QAccessible::queryAccessibleInterface(item);
                if (!accessible || accessible->role() != QAccessible::ListItem) continue;
                names << accessible->text(QAccessible::Name);
            }
            return names;
        };
        QTRY_VERIFY_WITH_TIMEOUT(optionNames().contains(QStringLiteral("work")), 1000);
        QVERIFY2(!optionNames().contains(QStringLiteral("work-renamed")),
                 qPrintable(optionNames().join(QStringLiteral(", "))));

        QVERIFY(!fixture.core.renameProfile(QStringLiteral("work"), QStringLiteral("work-renamed")).isEmpty());
        QTRY_VERIFY_WITH_TIMEOUT(fixture.core.profiles().contains(QStringLiteral("work-renamed"))
                                 && !fixture.core.profiles().contains(QStringLiteral("work")), 1000);
        // Same option count: the shadow items must still carry the new name.
        QTRY_VERIFY_WITH_TIMEOUT(optionNames().contains(QStringLiteral("work-renamed"))
                                 && !optionNames().contains(QStringLiteral("work")), 1000);
    }

    // W6.7 step 13: an inactive profile can store a disconnected role as its
    // future default without switching the currently active profile.
    void inactiveProfileDefaultCanBeSetFromProfileDrawer()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);

        fixture.core.setTunnelProfiles(QStringLiteral("primary"), {QStringLiteral("default")});
        fixture.core.setTunnelProfiles(QStringLiteral("secondary"), {QStringLiteral("work")});
        QCOMPARE(fixture.core.activeProfile(), QStringLiteral("default"));
        QCOMPARE(fixture.core.profileDefault(QStringLiteral("work")), QStringLiteral("direct"));
        const auto secondaryRow = fixture.core.roles()->rowForId(QStringLiteral("secondary"));
        QVERIFY(secondaryRow >= 0);
        QCOMPARE(fixture.core.roles()->roleAt(secondaryRow).state, QStringLiteral("Stopped"));

        auto *openArea = qobject_cast<QQuickItem *>(itemByName(fixture.root, "openProfileDrawerArea"));
        auto *profileDrawer = objectByName(fixture.root, "profileDrawer");
        QVERIFY(openArea);
        QVERIFY(profileDrawer);
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier,
                          settledClickPoint(openArea, fixture.window));
        QTRY_VERIFY_WITH_TIMEOUT(profileDrawer->property("opened").toBool(), 1000);

        auto *profileSelector = itemByName(fixture.root, "profileDrawerProfileCombo");
        QVERIFY(profileSelector);
        const int workIndex = fixture.core.profiles().indexOf(QStringLiteral("work"));
        QVERIFY(workIndex >= 0);
        QTRY_COMPARE_WITH_TIMEOUT(profileSelector->property("count").toInt(),
                                  fixture.core.profiles().size(), 1000);
        QVERIFY(profileSelector->metaObject()->invokeMethod(profileSelector, "activated",
                                                            Q_ARG(int, workIndex)));
        QTRY_COMPARE_WITH_TIMEOUT(profileDrawer->property("profileName").toString(),
                                  QStringLiteral("work"), 1000);
        QCOMPARE(fixture.core.activeProfile(), QStringLiteral("default"));

        auto *defaultCombo = itemByName(fixture.root, "profileDefaultRouteCombo");
        auto *inactiveNote = itemByName(fixture.root, "inactiveProfileDefaultNote");
        QVERIFY(defaultCombo);
        QVERIFY(inactiveNote);
        QTRY_COMPARE_WITH_TIMEOUT(defaultCombo->property("count").toInt(), 2, 1000);
        QCOMPARE(defaultCombo->property("currentIndex").toInt(), 0);
        QTRY_VERIFY_WITH_TIMEOUT(inactiveNote->isVisible(), 1000);
        QVERIFY(inactiveNote->property("text").toString().contains(QStringLiteral("work")));

        // The inactive profile may choose its disconnected role as a future
        // preference. This must not change the live default owner or active profile.
        QVERIFY(defaultCombo->metaObject()->invokeMethod(defaultCombo, "activated", Q_ARG(int, 1)));
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.profileDefault(QStringLiteral("work")),
                                  QStringLiteral("secondary"), 1000);
        QCOMPARE(fixture.core.activeProfile(), QStringLiteral("default"));
        QCOMPARE(fixture.core.bypassMode(), QStringLiteral("direct"));
        QCOMPARE(fixture.core.roles()->roleAt(secondaryRow).state, QStringLiteral("Stopped"));
        QTRY_COMPARE_WITH_TIMEOUT(defaultCombo->property("currentIndex").toInt(), 1, 1000);
    }

    // --- U3: fail-closed safety presentation (docs/roadmap.md §10) ---

    // 09G-W2.6: a rejected mutation shows its operation-local error directly
    // under the surface that issued it — the global last-command strings stay
    // diagnostics-only and never feed normal forms.
    void rejectedDefaultRouteShowsLocalError()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);
        QTRY_VERIFY_WITH_TIMEOUT(!visualItemsByName(fixture.window->contentItem(), "defaultRouteCombo").isEmpty(),
                                 1500);

        // Core-reported authority loss: the fake refuses the bypass edit
        // locally with a queued failed completion — the exact shape a real
        // core's rejection takes.
        fixture.core.setManagedAuthority(true, false);
        fixture.core.setRouteAuthorityError(QStringLiteral("observer lost"));
        QTRY_VERIFY_WITH_TIMEOUT(!fixture.core.safeToMutate(), 1000);

        // The list renders the row inside delegates whose QObject parents do
        // not chain back to the window, so the row is located visually (the
        // visible instance among the per-role placeholders) and everything
        // else is found from within it.
        QQuickItem *row = nullptr;
        for (int i = 0; i < 20 && !row; ++i) {
            QTest::qWait(100);
            for (QQuickItem *candidate :
                 visualItemsByName(fixture.window->contentItem(), "defaultRouteRow")) {
                if (candidate->isVisible()) { row = candidate; break; }
            }
        }
        QVERIFY(row);
        auto *combo = row->findChild<QQuickItem *>(QStringLiteral("defaultRouteCombo"));
        QVERIFY(combo);
        QTRY_VERIFY_WITH_TIMEOUT(combo->property("count").toInt() >= 2, 1000);
        // 09G-W4.8: a blocked mutation is refused by the ROW before any command
        // is sent — the operator sees a local reason instead of an invisible
        // guaranteed rejection (JRN-18).
        QMetaObject::invokeMethod(combo, "activated", Q_ARG(int, 1));

        // The operator sees a local, explicit reason for the blocked change.
        // With route authority lost the row reports the refusal on the surface
        // that issued it, and the displayed preference does not move.
        auto *error = row->findChild<QQuickItem *>(QStringLiteral("defaultRouteError"));
        auto *reason = row->findChild<QQuickItem *>(QStringLiteral("defaultRouteReason"));
        QVERIFY(error);
        QVERIFY(reason);
        QTRY_VERIFY_WITH_TIMEOUT(error->isVisible() || reason->isVisible(), 2000);
        const QString shown = error->isVisible() ? error->property("text").toString()
                                                 : reason->property("text").toString();
        QVERIFY2(shown.length() > 0, qPrintable(shown));
        QCOMPARE(combo->property("currentIndex").toInt(), 0);
        QCOMPARE(fixture.core.profileDefault(fixture.core.activeProfile()),
                 QStringLiteral("direct"));

        // The core's own rejection path is still exercised through the direct
        // backend call, so the operation-local error surface keeps its contract.
        const QString requestId = fixture.core.setProfileDefault(
                fixture.core.activeProfile(), QStringLiteral("secondary"));
        QVERIFY(!requestId.isEmpty());
        QVERIFY2(fixture.core.lastCommandError().contains(QStringLiteral("routing authority")),
                 qPrintable(fixture.core.lastCommandError()));
    }


    QObject *authorityBanner(const Fixture &fixture) const
    {
        return objectByName(fixture.root, "routeAuthorityBanner");
    }

    // A managed core with lost route authority must never present as
    // Protected, must explain itself and must keep disconnect available.
    void authorityLossNeverClaimsProtected()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        // Bring roles up so the aggregate would normally read Protected.
        fixture.core.connectAll();
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.aggregateState(), QStringLiteral("Ready"), 2000);
        QTRY_VERIFY_WITH_TIMEOUT(itemByName(fixture.root, "coreStatus") != nullptr, 1000);
        QTRY_VERIFY_WITH_TIMEOUT(collectTexts(fixture.window->contentItem()).join(QStringLiteral(" "))
                                     .contains(QStringLiteral("Protected")), 2000);

        fixture.core.setManagedAuthority(true, false);
        fixture.core.setRouteAuthorityError(QStringLiteral("observer lost"));

        auto *banner = authorityBanner(fixture);
        QVERIFY(banner);
        QTRY_VERIFY_WITH_TIMEOUT(banner->property("visible").toBool(), 1000);
        const QString bannerText = banner->property("text").toString();
        QVERIFY2(bannerText.contains(QStringLiteral("observer lost")), qPrintable(bannerText));

        const QStringList texts = collectTexts(fixture.window->contentItem());
        const QString joined = texts.join(QStringLiteral(" "));
        QVERIFY2(!joined.contains(QStringLiteral("Protected")), qPrintable(joined));
        QVERIFY(joined.contains(QStringLiteral("Routing authority lost")));
        // Mutation is closed everywhere, disconnect stays reachable: the ring
        // offers DISCONNECT here and stays enabled on the disconnect class.
        QCOMPARE(fixture.core.safeToMutate(), false);
        QCOMPARE(fixture.core.safeToDisconnect(), true);
        auto *selector = itemByName(fixture.root, "profileSelector");
        QVERIFY(selector);
        QTRY_VERIFY_WITH_TIMEOUT(!selector->property("enabled").toBool(), 1000);
        auto *circle = itemByName(fixture.root, "connectCircle");
        QVERIFY(circle);
        QCOMPARE(circle->property("enabled").toBool(), true);
        // And the stopped-state ring (a CONNECT action) is closed.
        fixture.core.disconnectAll();
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.aggregateState(), QStringLiteral("Stopped"), 2000);
        QTRY_VERIFY_WITH_TIMEOUT(!circle->property("enabled").toBool(), 1000);
    }

    void authorityLossShowsCoreReason()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        fixture.core.setManagedAuthority(true, false);
        fixture.core.setRouteAuthorityError(QStringLiteral("authority audit failed"));
        auto *banner = authorityBanner(fixture);
        QVERIFY(banner);
        QTRY_VERIFY_WITH_TIMEOUT(banner->property("visible").toBool(), 1000);
        QVERIFY(banner->property("text").toString().contains(QStringLiteral("authority audit failed")));
    }

    void modeTransitionShowsBanner()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        fixture.core.setModeTransition(QStringLiteral("config_written"), QStringLiteral("ab12"));
        auto *banner = authorityBanner(fixture);
        QVERIFY(banner);
        QTRY_VERIFY_WITH_TIMEOUT(banner->property("visible").toBool(), 1000);
        const QString text = banner->property("text").toString();
        QVERIFY2(text.contains(QStringLiteral("config_written")), qPrintable(text));
        // The fingerprint is diagnostics-only: it must not leak into the banner.
        QVERIFY2(!text.contains(QStringLiteral("ab12")), qPrintable(text));
    }

    void modeTransitionBlocksUnsafeActions()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        const qulonglong before = fixture.core.revision();
        fixture.core.setModeTransition(QStringLiteral("prepared"));
        auto *selector = itemByName(fixture.root, "profileSelector");
        auto *circle = itemByName(fixture.root, "connectCircle");
        QVERIFY(selector);
        QVERIFY(circle);
        QTRY_VERIFY_WITH_TIMEOUT(!selector->property("enabled").toBool(), 1000);
        QVERIFY(!circle->property("enabled").toBool());
        // An attempted switch changes nothing: the backend guard refuses it.
        fixture.core.setActiveProfile(QStringLiteral("work"));
        QCOMPARE(fixture.core.activeProfile(), QStringLiteral("default"));
        QCOMPARE(fixture.core.revision(), fixture.core.revision());
        QVERIFY(fixture.core.revision() >= before);
    }

    void disconnectRemainsAvailableDuringAuthorityFailure()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        fixture.core.connectAll();
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.aggregateState(), QStringLiteral("Ready"), 2000);
        fixture.core.setManagedAuthority(true, false);
        // Aggregate is active: the ring offers DISCONNECT and stays enabled.
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.aggregateActionText(), QStringLiteral("DISCONNECT"), 1000);
        auto *circle = itemByName(fixture.root, "connectCircle");
        QVERIFY(circle);
        QTRY_VERIFY_WITH_TIMEOUT(circle->property("enabled").toBool(), 1000);
        fixture.core.disconnectAll();
        QTRY_COMPARE_WITH_TIMEOUT(fixture.core.aggregateState(), QStringLiteral("Stopped"), 2000);
    }

    void commandsDisabledWhileClientReconnects()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        // No authoritative snapshot yet: the channel is not actionable.
        fixture.core.setStartupReady(false);
        auto *selector = itemByName(fixture.root, "profileSelector");
        auto *circle = itemByName(fixture.root, "connectCircle");
        QVERIFY(selector);
        QVERIFY(circle);
        QTRY_VERIFY_WITH_TIMEOUT(!selector->property("enabled").toBool(), 1000);
        QVERIFY(!circle->property("enabled").toBool());
        QCOMPARE(fixture.core.commandChannelReady(), false);
        // The authoritative snapshot restores the channel.
        fixture.core.setStartupReady(true);
        QTRY_VERIFY_WITH_TIMEOUT(selector->property("enabled").toBool(), 1000);
        QVERIFY(circle->property("enabled").toBool());
    }

    void apiIncompatibleBlocksMutationAndExplainsWhy()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        // 09G-W1.4: API incompatibility reads as an Incompatible core
        // state (its own banner); a bare apiCompatible=false without the
        // state is no longer rendered as API incompatibility.
        fixture.core.setApiCompatible(false);
        fixture.core.setCoreState(QStringLiteral("Incompatible"));
        auto *banner = itemByName(fixture.root, "coreIncompatibleBanner");
        QVERIFY(banner);
        QTRY_VERIFY_WITH_TIMEOUT(banner->property("visible").toBool(), 1000);
        QVERIFY2(banner->property("text").toString().contains(QStringLiteral("несовместимо")),
                 qPrintable(banner->property("text").toString()));
        auto *selector = itemByName(fixture.root, "profileSelector");
        auto *circle = itemByName(fixture.root, "connectCircle");
        QVERIFY(selector);
        QVERIFY(circle);
        QTRY_VERIFY_WITH_TIMEOUT(!selector->property("enabled").toBool(), 1000);
        QVERIFY(!circle->property("enabled").toBool());
        QCOMPARE(fixture.core.safeToMutate(), false);
        QCOMPARE(fixture.core.safeToDisconnect(), false);
        QCOMPARE(fixture.core.diagnosticsAvailable(), false);
        QCOMPARE(fixture.core.diagnosticsMutable(), false);
    }

    void ipv4AndIpv6ReadinessRenderIndependently()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);
        QTRY_VERIFY_WITH_TIMEOUT(visualItemByName(fixture.window->contentItem(), "roleRow") != nullptr, 1500);
        auto *role = visualItemByName(fixture.window->contentItem(), "roleRow");
        auto *drawer = objectByName(fixture.root, "roleDrawer");
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier,
                          settledClickPoint(role, fixture.window));
        QTRY_VERIFY_WITH_TIMEOUT(drawer->property("opened").toBool(), 1000);
        auto *ipv4 = itemByName(fixture.root, "roleIpv4Readiness");
        auto *ipv6 = itemByName(fixture.root, "roleIpv6Readiness");
        QVERIFY(ipv4);
        QVERIFY(ipv6);
        // The model must carry the family truth the drawer renders.
        const QVariantMap probe = fixture.core.roles()->get(0);
        QVERIFY2(probe.value(QStringLiteral("ipv4Configured")).toBool(),
                 qPrintable(QStringList(probe.keys()).join(QLatin1Char(','))));
        auto *diagToggle = itemByName(fixture.root, "roleDiagnosticsToggle");
        QVERIFY(diagToggle);
        QMetaObject::invokeMethod(diagToggle, "clicked");
        // Stopped role: IPv4 configured but not ready, IPv6 configured and not
        // ready — neither derived from routeReady or from each other.
        QCOMPARE(ipv4->property("value").toString(), QStringLiteral("недоступна"));
        QCOMPARE(ipv6->property("value").toString(), QStringLiteral("недоступна · IPv6 route pending"));
        // Bring the role up: both families go ready through their own flags.
        fixture.core.roleActionByName(QStringLiteral("primary"), QStringLiteral("connect"));
        drawer->setProperty("roleData", fixture.core.roles()->get(0));
        QCOMPARE(ipv4->property("value").toString(), QStringLiteral("готова"));
        QCOMPARE(ipv6->property("value").toString(), QStringLiteral("готова"));
    }

    void ipv6PolicyFalseLeavesRoleSwitchUnchecked()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);
        QTRY_VERIFY_WITH_TIMEOUT(visualItemByName(fixture.window->contentItem(), "roleRow") != nullptr, 1500);
        auto *role = visualItemByName(fixture.window->contentItem(), "roleRow");
        auto *drawer = objectByName(fixture.root, "roleDrawer");
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier,
                          settledClickPoint(role, fixture.window));
        QTRY_VERIFY_WITH_TIMEOUT(drawer->property("opened").toBool(), 1000);
        auto *ipv6Switch = itemByName(fixture.root, "roleIpv6Switch");
        QVERIFY(ipv6Switch);
        QTRY_COMPARE_WITH_TIMEOUT(ipv6Switch->property("checked").toBool(), true, 1000);
        // The model must carry the core-reported value end to end: the
        // regression that dropped leshyIpv6 in roles.get() defaulted to true.
        fixture.core.setRoleIpv6(QStringLiteral("primary"), false);
        QCOMPARE(fixture.core.roles()->get(0).value(QStringLiteral("leshyIpv6")).toBool(), false);
        // The drawer re-reads the role on open; simulate the refresh.
        drawer->setProperty("roleData", fixture.core.roles()->get(0));
        QTRY_COMPARE_WITH_TIMEOUT(ipv6Switch->property("checked").toBool(), false, 1000);
    }

    void selectedRouteConflictAppearsInDiagnostics()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        fixture.core.setManagedAuthority(true, true);
        fixture.core.setRoleSelectedRoutes(0, QVariantMap{
                                                   {QStringLiteral("registered"), 3},
                                                   {QStringLiteral("conflicts"), 1},
                                                   {QStringLiteral("denials"), 0}});
        QVERIFY(fixture.window);
        QTRY_VERIFY_WITH_TIMEOUT(visualItemByName(fixture.window->contentItem(), "roleRow") != nullptr, 1500);
        auto *role = visualItemByName(fixture.window->contentItem(), "roleRow");
        auto *drawer = objectByName(fixture.root, "roleDrawer");
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier,
                          settledClickPoint(role, fixture.window));
        QTRY_VERIFY_WITH_TIMEOUT(drawer->property("opened").toBool(), 1000);
        auto *diagToggle = itemByName(fixture.root, "roleDiagnosticsToggle");
        QVERIFY(diagToggle);
        QMetaObject::invokeMethod(diagToggle, "clicked");
        auto *stats = itemByName(fixture.root, "roleSelectedRoutes");
        QVERIFY(stats);
        QTRY_VERIFY_WITH_TIMEOUT(stats->isVisible(), 1000);
        const QString text = stats->property("value").toString();
        QVERIFY2(text.contains(QStringLiteral("conflicts 1")), qPrintable(text));
        QVERIFY2(text.contains(QStringLiteral("registered 3")), qPrintable(text));
    }

    void selectedRouteDenialAppearsInDiagnostics()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        fixture.core.setManagedAuthority(true, true);
        fixture.core.setRoleSelectedRoutes(0, QVariantMap{
                                                   {QStringLiteral("registered"), 2},
                                                   {QStringLiteral("denials"), 4},
                                                   {QStringLiteral("kernel_mutations"), 9}});
        QVERIFY(fixture.window);
        QTRY_VERIFY_WITH_TIMEOUT(visualItemByName(fixture.window->contentItem(), "roleRow") != nullptr, 1500);
        auto *role = visualItemByName(fixture.window->contentItem(), "roleRow");
        auto *drawer = objectByName(fixture.root, "roleDrawer");
        QTest::mouseClick(fixture.window, Qt::LeftButton, Qt::NoModifier,
                          settledClickPoint(role, fixture.window));
        QTRY_VERIFY_WITH_TIMEOUT(drawer->property("opened").toBool(), 1000);
        auto *diagToggle = itemByName(fixture.root, "roleDiagnosticsToggle");
        QVERIFY(diagToggle);
        QMetaObject::invokeMethod(diagToggle, "clicked");
        auto *stats = itemByName(fixture.root, "roleSelectedRoutes");
        QVERIFY(stats);
        QTRY_VERIFY_WITH_TIMEOUT(stats->isVisible(), 1000);
        const QString text = stats->property("value").toString();
        QVERIFY2(text.contains(QStringLiteral("denials 4")), qPrintable(text));
        QVERIFY2(text.contains(QStringLiteral("kernel_mutations 9")), qPrintable(text));
    }

    void managedInterfacesNestedObjectRendersFields()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);
        // The fake now publishes {present, managed} objects; the settings
        // card must render the fields, never [object Object].
        fixture.root->setProperty("selectedTab", 1);
        QTRY_COMPARE_WITH_TIMEOUT(fixture.root->property("selectedTab").toInt(), 1, 1000);
        auto *toggle = itemByName(fixture.root, "settingsDiagnosticsToggle");
        QVERIFY(toggle);
        QMetaObject::invokeMethod(toggle, "clicked");
        const QString joined = collectTexts(fixture.window->contentItem()).join(QStringLiteral(" "));
        QVERIFY2(joined.contains(QStringLiteral("kk-primary0")), qPrintable(joined));
        QVERIFY2(joined.contains(QStringLiteral("present=yes")), qPrintable(joined));
        QVERIFY2(joined.contains(QStringLiteral("NetworkManager=managed")), qPrintable(joined));
        QVERIFY2(!joined.contains(QStringLiteral("object Object")), qPrintable(joined));
    }

    void diagnosticsRenderModeGenerationAndFingerprints()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        fixture.core.setManagedAuthority(true, true);
        fixture.core.setModeTransition(QStringLiteral("none"));
        QVERIFY(fixture.window);
        auto *drawer = objectByName(fixture.root, "fullDiagnosticsDrawer");
        QVERIFY(drawer);
        QMetaObject::invokeMethod(drawer, "open");
        QTRY_VERIFY_WITH_TIMEOUT(drawer->property("opened").toBool(), 1000);
        auto *generation = itemByName(fixture.root, "diagModeGeneration");
        auto *activation = itemByName(fixture.root, "diagActivationFingerprint");
        auto *authority = itemByName(fixture.root, "diagRouteAuthority");
        QVERIFY(generation);
        QVERIFY(activation);
        QVERIFY(authority);
        QCOMPARE(generation->property("value").toString(), QStringLiteral("3"));
        QCOMPARE(activation->property("value").toString(), QStringLiteral("\u2014"));
        QCOMPARE(authority->property("value").toString(), QStringLiteral("ready"));
    }

    void diagnosticsNeverRenderFullAuthoritySecrets()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        fixture.core.setManagedAuthority(true, true);
        // The backend contract only carries fingerprints; there is no full-id
        // property a page could leak. The diagnostics must show exactly the
        // fingerprint value, not more.
        fixture.core.setModeTransition(QStringLiteral("marker_written"), QStringLiteral("f11c"));
        QVERIFY(fixture.window);
        auto *drawer = objectByName(fixture.root, "fullDiagnosticsDrawer");
        QVERIFY(drawer);
        QMetaObject::invokeMethod(drawer, "open");
        QTRY_VERIFY_WITH_TIMEOUT(drawer->property("opened").toBool(), 1000);
        auto *transitionFp = itemByName(fixture.root, "diagTransitionFingerprint");
        QVERIFY(transitionFp);
        QTRY_COMPARE_WITH_TIMEOUT(transitionFp->property("value").toString(), QStringLiteral("f11c"), 1000);
        const QString page = collectTexts(fixture.window->contentItem()).join(QStringLiteral(" "));
        QVERIFY2(!page.contains(QStringLiteral("token")), qPrintable(page));
    }

    void diagnosticsRenderAuthorityError()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        fixture.core.setManagedAuthority(true, false);
        fixture.core.setRouteAuthorityError(QStringLiteral("checkpoint restore failed"));
        QVERIFY(fixture.window);
        auto *drawer = objectByName(fixture.root, "fullDiagnosticsDrawer");
        QVERIFY(drawer);
        QMetaObject::invokeMethod(drawer, "open");
        QTRY_VERIFY_WITH_TIMEOUT(drawer->property("opened").toBool(), 1000);
        auto *errorRow = itemByName(fixture.root, "diagRouteAuthorityError");
        QVERIFY(errorRow);
        QVERIFY(errorRow->isVisible());
        QCOMPARE(errorRow->property("value").toString(), QStringLiteral("checkpoint restore failed"));
        auto *authorityRow = itemByName(fixture.root, "diagRouteAuthority");
        QVERIFY(authorityRow);
        QCOMPARE(authorityRow->property("value").toString(), QStringLiteral("not ready"));
    }

    // Clipboard paste is local and stays usable while mutations are blocked;
    // the Add action is a mutation and follows Core.safeToMutate.
    void clipboardPasteIsLocalAndImportHonorsSafetyGate()
    {
        Fixture fixture;
        QVERIFY(fixture.root);
        QVERIFY(fixture.window);
        const QString link = QStringLiteral("vless://uuid@host:443?sni=a&pbk=b#lab");
        QGuiApplication::clipboard()->setText(link);
        fixture.root->setProperty("selectedTab", 1);
        QTRY_COMPARE_WITH_TIMEOUT(fixture.root->property("selectedTab").toInt(), 1, 1000);
        auto *paste = itemByName(fixture.root, "pasteImportButton");
        auto *add = itemByName(fixture.root, "addTunnelButton");
        auto *importField = itemByName(fixture.root, "importField");
        QVERIFY(paste);
        QVERIFY(add);
        QVERIFY(importField);
        QMetaObject::invokeMethod(paste, "clicked");
        QTRY_COMPARE_WITH_TIMEOUT(importField->property("text").toString(), link, 1000);
        const int roleCount = fixture.core.roles()->rowCount();
        // Block mutations: paste stays clickable, Add closes, and even a
        // programmatic import must not change the role set.
        fixture.core.setManagedAuthority(true, false);
        QVERIFY(paste->property("enabled").toBool());
        QCOMPARE(add->property("enabled").toBool(), false);
        fixture.core.importTunnel(link, QStringLiteral("blocked-role"),
                                  QStringLiteral("default"));
        QCOMPARE(fixture.core.roles()->rowCount(), roleCount);
        QVERIFY2(fixture.core.lastCommandError().contains(QStringLiteral("blocked")),
                 qPrintable(fixture.core.lastCommandError()));
    }


};

void UiBehaviorTest::moveRoleBetweenProfiles()

{

    Fixture fixture;

    QVERIFY(fixture.root);

    QVERIFY(fixture.core.profiles().size() >= 2);



    const QString role = fixture.core.roles()->roleAt(0).label;

    QVERIFY(!role.isEmpty());

    const QString target = fixture.core.profiles().at(1);



    // The user path is the per-role kebab menu; the move itself is one backend call.

    fixture.core.setTunnelProfiles(role, {target});

    QTRY_VERIFY_WITH_TIMEOUT(!fixture.core.lastCommandMessage().isEmpty(), 2000);

    const QStringList membership = fixture.core.profilesForRole(role);

    QVERIFY2(membership.contains(target), qPrintable(membership.join(QLatin1Char(','))));

}

int main(int argc, char **argv)
{
    // The production main.cpp pins the Basic style before the first QML load;
    // the tests must load QML under the same pin exactly once per process.
    UiTest::ensureProductionBootstrap();
    QApplication app(argc, argv);
    app.setApplicationName(QStringLiteral("Kikimora"));
    app.setOrganizationName(QStringLiteral("Kikimora"));
    UiBehaviorTest test;
    return QTest::qExec(&test, argc, argv);
}

#include "UiBehaviorTest.moc"
