# The load test's JDBC clients (spec 020): acl-clients' driver, as a person's tool loads it, and a worker of virtual
# users over it - run as a Job in the namespace load
FROM eclipse-temurin:21-jdk
ARG ACL_JDBC_VERSION=0.2.0
ADD --chmod=644 --checksum=sha256:4bbfcc0f7b3f5d01a5fa485a6d25e63e0bdccee64aba28b9d3055babb8fb7ea0 \
    https://github.com/hugr-lab/acl-clients/releases/download/v${ACL_JDBC_VERSION}/acl-jdbc-${ACL_JDBC_VERSION}-all.jar \
    /opt/acl-jdbc.jar
COPY *.java /opt/src/
# PoolWorker: the driver's pool acting for users (spec 034), its comparison of an answer checked here
RUN javac -cp /opt/acl-jdbc.jar -d /opt/classes /opt/src/*.java \
    && java -cp /opt/acl-jdbc.jar:/opt/classes PoolWorker --test
USER 10001
# Arrow's memory reads java.nio's buffers
ENTRYPOINT ["java", "--add-opens=java.base/java.nio=ALL-UNNAMED", "-cp", "/opt/acl-jdbc.jar:/opt/classes", "Worker"]
