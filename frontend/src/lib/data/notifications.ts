import type { NotificationsRecord } from './pocketbase-types.ts';

/** A notice as the message center shows it (the notifications collection's record). */
export type Notice = NotificationsRecord;

export type Severity = Notice['severity'];
export type Source = Notice['source'];

export type NoticeFilter = {
	/** active = not resolved, resolved = resolved, all = both. */
	state: 'active' | 'resolved' | 'all';
	severity: Severity | 'all';
	source: Source | 'all';
};

export const defaultFilter: NoticeFilter = { state: 'active', severity: 'all', source: 'all' };

export const SEVERITY_LABELS: Record<Severity, string> = {
	info: 'Info',
	warning: 'Warning',
	error: 'Error'
};

export const SOURCE_LABELS: Record<Source, string> = {
	library: 'Library',
	parts: 'Parts',
	system: 'System',
	project: 'Project',
	agent: 'Agent'
};

/** Higher is more severe. */
const SEVERITY_RANK: Record<Severity, number> = { info: 0, warning: 1, error: 2 };

export function isResolved(notice: Notice): boolean {
	return !!notice.resolved;
}

export function isUnread(notice: Notice, userId: string): boolean {
	return !(notice.readBy ?? []).includes(userId);
}

/** Active notices the user has not read yet; this is the bell's count. */
export function unreadCount(notices: Notice[], userId: string): number {
	return notices.filter((notice) => !isResolved(notice) && isUnread(notice, userId)).length;
}

export function filterNotices(notices: Notice[], filter: NoticeFilter): Notice[] {
	return notices.filter((notice) => {
		if (filter.state === 'active' && isResolved(notice)) return false;
		if (filter.state === 'resolved' && !isResolved(notice)) return false;
		if (filter.severity !== 'all' && notice.severity !== filter.severity) return false;
		if (filter.source !== 'all' && notice.source !== filter.source) return false;
		return true;
	});
}

/** Most severe first, then the most recently seen. Does not modify the input. */
export function sortNotices(notices: Notice[]): Notice[] {
	return [...notices].sort(
		(a, b) =>
			SEVERITY_RANK[b.severity] - SEVERITY_RANK[a.severity] ||
			(b.lastSeen ?? '').localeCompare(a.lastSeen ?? '')
	);
}

/** Applies a realtime event to the list: create/update replace or add, delete removes. */
export function applyNoticeEvent(notices: Notice[], action: string, record: Notice): Notice[] {
	const others = notices.filter((notice) => notice.id !== record.id);
	return action === 'delete' ? others : [...others, record];
}

/** The badge text for the bell: nothing for 0, "99+" beyond 99. */
export function badgeLabel(count: number): string {
	if (count <= 0) return '';
	return count > 99 ? '99+' : String(count);
}
