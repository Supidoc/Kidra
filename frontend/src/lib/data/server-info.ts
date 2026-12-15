import { apiUrl } from './client.ts';

/** The response of the public `GET /api/kidra/info`. */
export type ServerInfo = {
	version: string;
	commit: string;
	environment: string;
	kicadCli: boolean;
	kicadVersion: string;
};

/** Where the source code is published (AGPL section 13). */
export const SOURCE_URL = 'https://github.com/Supidoc/Kidra';

/** Loads the server info; null when the server can't be reached. */
export async function loadServerInfo(fetchFn: typeof fetch = fetch): Promise<ServerInfo | null> {
	try {
		const response = await fetchFn(apiUrl('/api/kidra/info'));
		return response.ok ? ((await response.json()) as ServerInfo) : null;
	} catch {
		return null;
	}
}

/**
 * The version to show: the server's (dev and test builds carry the commit, e.g.
 * 0.2.0+b33b56e), else the frontend's build version. A local server reports "dev".
 */
export function versionLabel(info: ServerInfo | null, buildVersion: string): string {
	const version = info?.version?.trim();
	if (!version) return `v${buildVersion}`;
	if (version === 'dev') return `v${buildVersion}-local`;
	return `v${version.replace(/^v/, '')}`;
}

/** A badge for every environment except prod (and unset), e.g. "DEV" or "TEST". */
export function environmentBadge(info: ServerInfo | null): string | null {
	const environment = info?.environment?.trim().toLowerCase();
	if (!environment || environment === 'prod') return null;
	return environment.toUpperCase();
}

const COMMIT_PATTERN = /^[0-9a-f]{7,40}$/;

/** The running commit, shortened to 7 characters; null when the build didn't record one. */
export function shortCommit(info: ServerInfo | null): string | null {
	const commit = info?.commit?.trim().toLowerCase() ?? '';
	return COMMIT_PATTERN.test(commit) ? commit.slice(0, 7) : null;
}

/** Link to the running commit's source, else to the repository. */
export function sourceUrl(info: ServerInfo | null): string {
	const commit = info?.commit?.trim().toLowerCase() ?? '';
	return COMMIT_PATTERN.test(commit) ? `${SOURCE_URL}/tree/${commit}` : SOURCE_URL;
}
