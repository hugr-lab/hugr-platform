-- northwind's orders by country - from the platform's PostgreSQL source into a mart in its DuckLake
{{ config(materialized='table', database='taxi', schema='marts', alias='orders_by_country_' ~ var('runner')) }}
select ship_country, count(*) as orders, sum(freight) as freight
from sales.orders
group by all
