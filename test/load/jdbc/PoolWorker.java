import io.github.hugrlab.acl.jdbc.AclPool;
import io.github.hugrlab.acl.jdbc.ActAs;
import io.github.hugrlab.acl.jdbc.Credential;
import io.github.hugrlab.acl.jdbc.PoolError;
import java.net.http.HttpClient;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.sql.Connection;
import java.sql.ResultSet;
import java.sql.Statement;
import java.time.Duration;
import java.util.ArrayList;
import java.util.Base64;
import java.util.Collections;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Random;
import java.util.TreeMap;
import java.util.concurrent.Callable;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/**
 * Spec 034's Java pool client: one AclPool whose threads act for the users of LOAD_POOL_USERS in turn. Each answer says
 * whom it was for (the subject the node saw, a reader's area) and is compared with the token that was sent. The files are
 * the Go client's (test/load/pool/go). Exit 1 when a statement failed or was answered for somebody else. {@code --test}
 * checks the comparison itself, with no node: the image's build runs it.
 */
public class PoolWorker {
	record User(String name, String group, String area, Callable<String> token) {
	}

	record Cls(String name, int weight, String group, String check, String sql) {
	}

	record Verdict(boolean ok, boolean wrong, String detail) {
	}

	static final class Tally {
		int fail, wrong, lost;
		final List<Long> micros = new ArrayList<>();
		final Map<String, Integer> details = new LinkedHashMap<>();
	}

	static String subject(String token) {
		String[] parts = token.split("\\.");
		if (parts.length != 3) {
			return "";
		}
		try {
			Matcher m = Pattern.compile("\"sub\"\\s*:\\s*\"([^\"]+)\"")
			                .matcher(new String(Base64.getUrlDecoder().decode(parts[1]), StandardCharsets.UTF_8));
			return m.find() ? m.group(1) : "";
		} catch (IllegalArgumentException e) {
			return "";
		}
	}

	static Verdict judge(String check, String subject, String area, List<String[]> rows, String error) {
		if (check.startsWith("!")) {
			if (error == null) {
				return new Verdict(false, true, "answered, a refusal expected");
			}
			return error.contains(check.substring(1)) ? new Verdict(true, false, "") : new Verdict(false, false, error);
		}
		if (error != null) {
			return new Verdict(false, false, error);
		}
		if (subject.isEmpty() || rows.isEmpty()) {
			return new Verdict(false, false, "no answer to compare");
		}
		for (String[] row : rows) {
			if (!subject.equals(row[0])) {
				return new Verdict(false, true, "answered for another subject");
			}
			if (check.equals("area") && (row.length < 2 || !area.equals(row[1]))) {
				return new Verdict(false, true, "a row of another area");
			}
		}
		return new Verdict(true, false, "");
	}

	static void test() {
		List<String[]> mine = List.<String[]>of(new String[] {"a", "eu"});
		List<String[]> mixed = List.of(new String[] {"a", "eu"}, new String[] {"b", "eu"});
		List<String[]> areas = List.of(new String[] {"a", "eu"}, new String[] {"a", "us"});
		expect(judge("me", "a", "", mine, null), true, false);
		expect(judge("me", "a", "", mixed, null), false, true);
		expect(judge("area", "a", "eu", mine, null), true, false);
		expect(judge("area", "a", "eu", areas, null), false, true);
		expect(judge("me", "a", "", List.of(), null), false, false);
		expect(judge("me", "", "", mine, null), false, false);
		expect(judge("!sales", "a", "", List.of(), "no sales"), true, false);
		expect(judge("!sales", "a", "", mine, null), false, true);
		expect(judge("me", "a", "", List.of(), "timeout"), false, false);
		if (!subject("e30.eyJzdWIiOiJ1LTEifQ.x").equals("u-1") || !subject("nonsense").isEmpty()) {
			throw new AssertionError("subject");
		}
		System.out.println("PoolWorker: ok");
	}

	static void expect(Verdict got, boolean ok, boolean wrong) {
		if (got.ok() != ok || got.wrong() != wrong) {
			throw new AssertionError(got + ", not ok " + ok + " wrong " + wrong);
		}
	}

	/** an application's token, renewed every four minutes (Keycloak's lives five, Entra's an hour) */
	static Callable<String> client(HttpClient http, String url, String id, Path secret) {
		return new Callable<>() {
			String token;
			long until;

			@Override
			public synchronized String call() throws Exception {
				if (token == null || System.nanoTime() > until) {
					token = Worker.token(http, url, id, Files.readString(secret).trim());
					until = System.nanoTime() + 240_000_000_000L;
				}
				return token;
			}
		};
	}

	static List<String[]> lines(String path, int n) throws Exception {
		List<String[]> out = new ArrayList<>();
		for (String line : Files.readAllLines(Path.of(path))) {
			if (!line.isBlank()) {
				String[] f = line.split("\\|", n);
				if (f.length != n) {
					throw new IllegalArgumentException(path + ": " + line);
				}
				out.add(f);
			}
		}
		return out;
	}

	public static void main(String[] args) throws Exception {
		if (args.length > 0 && args[0].equals("--test")) {
			test();
			return;
		}
		String ca = Worker.env("LOAD_CA"), url = Worker.env("LOAD_TOKEN_URL"), self = Worker.env("LOAD_CLIENT");
		Path secret = Path.of(Worker.env("LOAD_SECRET_FILE"));
		HttpClient http = Worker.http(ca);
		List<User> users = new ArrayList<>();
		users.add(new User("the pool", "pool", "", client(http, url, self, secret)));
		for (String[] f : lines(Worker.env("LOAD_POOL_USERS"), 4)) {
			Callable<String> token = f[3].startsWith("@")
			    ? () -> Files.readString(Path.of(f[3].substring(1))).trim()
			    : client(http, url, f[3], Path.of(Worker.env("LOAD_SECRETS"), "principal-" + f[0]));
			users.add(new User(f[0], f[1], f[2], token));
		}
		List<Cls> classes = new ArrayList<>();
		for (String[] f : lines(Worker.env("LOAD_CLASSES"), 5)) {
			classes.add(new Cls(f[0], Integer.parseInt(f[1]), f[2], f[3], f[4]));
		}
		AclPool.Builder builder = AclPool.builder("jdbc:acl://" + Worker.env("LOAD_DOOR"))
		                              .clientCredentials(self, Credential.file(secret))
		                              .property("tlsRootCerts", ca)
		                              .maxSize(Integer.parseInt(Worker.env("LOAD_POOL_SIZE")))
		                              .affinity(!"0".equals(System.getenv("LOAD_AFFINITY")))
		                              .connectionTimeout(Duration.ofMinutes(3));
		String scope = System.getenv("LOAD_TOKEN_SCOPE");
		if (scope != null && !scope.isEmpty()) {
			builder.scope(scope);
		}
		Map<String, Tally> tallies = new TreeMap<>();
		long deadline = System.nanoTime() + Long.parseLong(Worker.env("LOAD_SECONDS")) * 1_000_000_000L;
		try (AclPool pool = builder.build()) {
			List<Thread> threads = new ArrayList<>();
			for (int i = 0; i < Integer.parseInt(Worker.env("LOAD_USERS")); i++) {
				threads.add(Thread.ofPlatform().start(() -> {
					Random r = new Random();
					while (System.nanoTime() < deadline) {
						statement(pool, users, classes, r, tallies);
						try {
							Thread.sleep(100);
						} catch (InterruptedException e) {
							return;
						}
					}
				}));
			}
			for (Thread t : threads) {
				t.join();
			}
			boolean good = report(tallies);
			System.out.println(pool.stats());
			if (!good) {
				System.exit(1);
			}
		}
	}

	static void statement(AclPool pool, List<User> users, List<Cls> classes, Random r, Map<String, Tally> tallies) {
		User user = users.get(r.nextInt(users.size()));
		List<Cls> mine = classes.stream().filter(c -> c.group().equals(user.group()) || c.group().equals("*")).toList();
		if (mine.isEmpty()) {
			return;
		}
		Cls cls = mine.get(0);
		int pick = r.nextInt(mine.stream().mapToInt(Cls::weight).sum());
		for (Cls c : mine) {
			pick -= c.weight();
			if (pick < 0) {
				cls = c;
				break;
			}
		}
		List<User> others = users.stream().filter(u -> u.group().equals(user.group()) && u != user).toList();
		String other = others.isEmpty() ? "nobody" : others.get(r.nextInt(others.size())).name();
		String sql = Worker.render(cls.sql(), r).replace("{user}", user.name()).replace("{other}", other);
		String sent = "", error = null;
		boolean lost = false;
		List<String[]> rows = new ArrayList<>();
		long began = System.nanoTime();
		try {
			sent = user.token().call();
			try (Connection c = user.group().equals("pool") ? pool.getConnection() : pool.getConnection(ActAs.token(sent));
			     Statement st = c.createStatement(); ResultSet rs = st.executeQuery(sql)) {
				int n = rs.getMetaData().getColumnCount();
				while (rs.next()) {
					String[] row = new String[n];
					for (int i = 0; i < n; i++) {
						row[i] = rs.getString(i + 1);
					}
					rows.add(row);
				}
			}
		} catch (Exception e) {
			error = String.valueOf(e.getMessage());
			PoolError kind = PoolError.of(e);
			lost = kind != null && kind.isSessionLost();
		}
		long micros = (System.nanoTime() - began) / 1000;
		Verdict v = lost ? new Verdict(false, false, error) : judge(cls.check(), subject(sent), user.area(), rows, error);
		synchronized (tallies) {
			Tally t = tallies.computeIfAbsent(cls.name(), k -> new Tally());
			if (v.ok()) {
				t.micros.add(micros);
			} else if (lost) {
				t.lost++;
			} else {
				t.fail++;
				t.wrong += v.wrong() ? 1 : 0;
			}
			if (!v.detail().isEmpty() && t.details.size() < 8) {
				String d = Worker.TOKEN.matcher(v.detail()).replaceAll("<token>").replace('\n', ' ');
				t.details.merge(user.name() + ": " + d.substring(0, Math.min(d.length(), 240)), 1, Integer::sum);
			}
		}
	}

	static boolean report(Map<String, Tally> tallies) {
		boolean good = !tallies.isEmpty();
		System.out.printf("%-22s %7s %5s %5s %5s %9s %9s %9s%n", "pool class", "ok", "fail", "WRONG", "lost", "p50 ms", "p95 ms",
		    "p99 ms");
		for (var e : tallies.entrySet()) {
			Tally t = e.getValue();
			Collections.sort(t.micros);
			System.out.printf("%-22s %7d %5d %5d %5d %9.1f %9.1f %9.1f%n", e.getKey(), t.micros.size(), t.fail, t.wrong, t.lost,
			    Worker.percentile(t.micros, 50) / 1000.0, Worker.percentile(t.micros, 95) / 1000.0,
			    Worker.percentile(t.micros, 99) / 1000.0);
			t.details.forEach((d, n) -> System.out.println("    " + n + " x " + d));
			good &= t.fail == 0;
		}
		return good;
	}
}
